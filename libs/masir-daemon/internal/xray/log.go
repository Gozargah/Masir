package xray

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	applog "github.com/xtls/xray-core/app/log"
	clog "github.com/xtls/xray-core/common/log"
	xserial "github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"google.golang.org/protobuf/proto"
)

// LogSink receives Xray's own warnings and errors, so `masir logs` can show them.
// The main Xray instance writes its error log to a file. Latency probes run
// in separate processes with logging disabled.
var (
	logSinkMu sync.RWMutex
	logSink   func(level, msg string)
)

// SetLogSink installs the sink. Call it before Xray starts.
func SetLogSink(sink func(level, msg string)) {
	logSinkMu.Lock()
	logSink = sink
	logSinkMu.Unlock()
}

func currentLogSink() func(level, msg string) {
	logSinkMu.RLock()
	defer logSinkMu.RUnlock()
	return logSink
}

// takeErrorLog moves an error log file out of cfg, for Masir to write. It returns nil if
// cfg has none.
func takeErrorLog(cfg *core.Config) (*applog.Config, error) {
	for i, app := range cfg.App {
		settings, err := app.GetInstance()
		if err != nil {
			return nil, err
		}
		if l, ok := settings.(*applog.Config); ok && l.ErrorLogType == applog.LogType_File {
			rest := proto.CloneOf(l)
			rest.ErrorLogType, rest.ErrorLogPath = applog.LogType_None, ""
			cfg.App[i] = xserial.ToTypedMessage(rest)
			return l, nil
		}
	}
	return nil, nil
}

func newErrorLog(cfg *applog.Config, xray clog.Handler) (*teeHandler, error) {
	mask4, mask6, err := applog.ParseMaskAddress(cfg.MaskAddress)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(cfg.ErrorLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &teeHandler{
		file:   f,
		logger: log.New(f, "", log.Ldate|log.Ltime|log.Lmicroseconds),
		sink:   currentLogSink(),
		level:  cfg.ErrorLogLevel,
		xray:   xray,
		mask:   cfg.MaskAddress != "",
		mask4:  mask4,
		mask6:  mask6,
	}, nil
}

// teeHandler keeps Xray's error log file and also feeds the daemon's log stream. The rest
// goes to Xray's own logger.
// It writes the file directly rather than through Xray's background logger, so Close
// actually releases the file (important on Windows, where an open log file blocks
// temp-directory cleanup and reinstalls).
type teeHandler struct {
	mu     sync.Mutex
	file   *os.File
	logger *log.Logger
	sink   func(level, msg string)
	level  clog.Severity
	xray   clog.Handler

	mask         bool // the config's maskAddress
	mask4, mask6 int
}

func (*teeHandler) Start() error { return nil }

func (h *teeHandler) Severity() clog.Severity { return h.level }

// Close closes the file synchronously when Xray shuts down.
func (h *teeHandler) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file == nil {
		return nil
	}
	err := h.file.Close()
	h.file, h.logger = nil, nil
	return err
}

func (h *teeHandler) Handle(msg clog.Message) {
	gm, ok := msg.(*clog.GeneralMessage)
	if !ok {
		h.xray.Handle(msg)
		return
	}
	if gm.Severity > h.level {
		return
	}
	if h.mask {
		content := &applog.MaskedMsgWrapper{Message: plainText(fmt.Sprint(gm.Content)), Mask4: h.mask4, Mask6: h.mask6}
		gm = &clog.GeneralMessage{Severity: gm.Severity, Content: content.String()}
	}
	h.mu.Lock()
	if h.logger != nil {
		h.logger.Print(gm.String())
	}
	h.mu.Unlock()

	if h.sink == nil {
		return
	}
	text := strings.TrimSpace(fmt.Sprint(gm.Content))
	if text == "" {
		return
	}
	h.sink(severityLevel(gm.Severity), text)
}

type plainText string

func (t plainText) String() string { return string(t) }

func severityLevel(s clog.Severity) string {
	switch s {
	case clog.Severity_Error:
		return "error"
	case clog.Severity_Warning:
		return "warn"
	case clog.Severity_Debug:
		return "debug"
	default:
		return "info"
	}
}
