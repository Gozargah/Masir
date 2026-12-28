package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/daemonlog"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// logs.go follows the daemon's log while the Recent Logs page is open. One goroutine
// reads the stream and redacts each entry as it arrives, so no other part of the app ever
// holds the raw text; the page takes what has gathered a few times a second.
// logs_view.go draws the page.

const (
	// logKeep is how many lines the page holds, and logKeepProblems how many warnings and
	// errors it holds besides: at debug level a burst would push the one error that
	// matters out of the first in a second.
	logKeep         = 500
	logKeepProblems = 200
	// logTextMax bounds one line. An error can carry a whole response.
	logTextMax = 2000
	// logUpdateEvery is how long lines gather before the page takes them, all at once.
	logUpdateEvery = 100 * time.Millisecond
	logCallTimeout = 5 * time.Second
	logRetryEvery  = time.Second
)

// startLogReader runs the reader. It lives as long as the page, so tests whose work runs
// inline must not start one.
var startLogReader = func(a *app, read func()) { a.async(read) }

type logLevel int

const (
	logDebug logLevel = iota
	logInfo
	logWarning
	logError
)

func logLevelOf(s string) logLevel {
	switch strings.ToLower(s) {
	case "debug":
		return logDebug
	case "warn", "warning":
		return logWarning
	case "error":
		return logError
	}
	return logInfo
}

func (l logLevel) String() string {
	return [...]string{"Debug", "Info", "Warning", "Error"}[l]
}

// logLine is one entry of the daemon's log, ready to show and to copy: its text is
// redacted already, and it never changes.
type logLine struct {
	at    time.Time
	clock string // the time as the page shows it
	level logLevel
	text  string
}

// newLogLine is nil for an entry with nothing to show.
func newLogLine(e *pb.LogEntry) *logLine {
	text := strings.TrimSpace(daemonlog.Redact(e.GetMessage()))
	if text == "" {
		return nil
	}
	if len(text) > logTextMax {
		// Only now: a secret cut in half is one redaction doesn't recognize.
		cut := logTextMax
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	at := time.UnixMilli(e.GetTimestampMs())
	format := "15:04:05"
	if y, m, d := nowTime().Date(); at.Year() != y || at.Month() != m || at.Day() != d {
		format = "Jan 2 15:04:05"
	}
	return &logLine{at: at, clock: at.Format(format), level: logLevelOf(e.GetLevel()), text: text}
}

// logLines are the newest lines, oldest first, and the newest of its warnings and errors.
// The slices are replaced, never changed in place: the list may still hold them.
type logLines struct{ all, problems []*logLine }

func (l *logLines) add(more logLines) {
	l.all = lastLines(logKeep, l.all, more.all)
	l.problems = lastLines(logKeepProblems, l.problems, more.problems)
}

func lastLines(limit int, old, more []*logLine) []*logLine {
	if len(more) == 0 {
		return old
	}
	more = more[max(0, len(more)-limit):]
	old = old[max(0, len(old)+len(more)-limit):]
	return append(append(make([]*logLine, 0, len(old)+len(more)), old...), more...)
}

// push adds one line as it is read, in place. The slices are cut back only once they are
// twice too long, so a burst doesn't copy them for every line.
func (l *logLines) push(line *logLine) {
	add := func(lines []*logLine, limit int) []*logLine {
		if len(lines) >= 2*limit {
			lines = append(lines[:0], lines[len(lines)-limit+1:]...)
		}
		return append(lines, line)
	}
	l.all = add(l.all, logKeep)
	if line.level >= logWarning {
		l.problems = add(l.problems, logKeepProblems)
	}
}

// logPhase is where the reader stands with the daemon.
type logPhase int

const (
	logReading logPhase = iota // asking for the log, or for its history
	logLive                    // the history is in, and new lines follow
	logFailed                  // the daemon didn't give its log; the reader tries again
)

// logState is the Recent Logs page.
type logState struct {
	session  uint64 // the page's current opening; what an earlier one still sends is dropped
	cancel   context.CancelFunc
	phase    logPhase
	lines    logLines
	problems bool // show only warnings and errors
}

func (st *logState) shown() []*logLine {
	if st.problems {
		return st.lines.problems
	}
	return st.lines.all
}

// openLogs shows the page, which follows the log for as long as it is open.
func (a *app) openLogs() {
	// Reading the log is part of reading the results, so they are there on return.
	a.checks.keep = a.path == troubleshootingPath && !a.checks.running
	a.openPage(logsPath)
}

func (a *app) enterLogs() {
	a.leaveLogs()
	st := &a.logs
	st.lines, st.phase = logLines{}, logReading
	bump(a.uiLogs)
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel
	r := &logReader{d: a.d, seen: daemonlog.NewWindow(daemonlog.History)}
	session := st.session
	r.wake = func() {
		a.post(func() {
			lines, phase := r.take()
			if st.session != session {
				return
			}
			st.lines.add(lines)
			st.phase = phase
			bump(a.uiLogs)
		})
	}
	startLogReader(a, func() { r.follow(ctx) })
}

// leaveLogs closes the stream. The lines stay until the page opens again: it still shows
// them as it slides out.
func (a *app) leaveLogs() {
	st := &a.logs
	st.session++
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
}

// logReader reads the daemon's log for one opening of the page, through as many streams
// as that takes. Only take is called from another goroutine.
type logReader struct {
	d    pb.DaemonServiceClient
	wake func() // has the main thread call take
	seen *daemonlog.Window

	mu     sync.Mutex
	lines  logLines // read and not taken yet
	phase  logPhase
	waking bool // a wake is due, and will take what comes until then
}

// follow keeps a stream open until ctx ends: a daemon that goes away (it stopped, or an
// update replaced it) is asked again when it answers. It never starts one.
func (r *logReader) follow(ctx context.Context) {
	for ctx.Err() == nil {
		err := r.stream(ctx)
		if ctx.Err() != nil {
			return
		}
		phase := logReading
		if err != nil && !errors.Is(err, io.EOF) {
			phase = logFailed
		}
		r.setPhase(phase)
		sleep(ctx, logRetryEvery)
	}
}

// stream reads one stream to its end. The history a daemon replays may hold lines the page
// has from an earlier stream, so each is counted against what was seen, as `masir logs`
// does.
func (r *logReader) stream(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The app's connection lives as long as the app, and may be waiting to retry a daemon
	// that has restarted since.
	sctx, scancel := context.WithTimeout(ctx, logCallTimeout)
	res, err := r.d.GetStatus(sctx, &pb.GetStatusRequest{}, grpc.WaitForReady(true))
	scancel()
	if err != nil {
		return err
	}
	if !res.GetStatus().GetLogReplayMarker() {
		return r.streamUnmarked(ctx)
	}
	stream, err := r.d.StreamLogs(ctx, &pb.StreamLogsRequest{Follow: true, ReplayMarker: true})
	if err != nil {
		return err
	}
	if _, err := r.replay(stream); err != nil {
		return err
	}
	return r.live(stream, nil)
}

// streamUnmarked follows a daemon that doesn't say where its history ends. It is asked for
// the history alone first, which ends with the stream, and then to follow, which sends the
// history again.
func (r *logReader) streamUnmarked(ctx context.Context) error {
	stream, err := r.d.StreamLogs(ctx, &pb.StreamLogsRequest{})
	if err != nil {
		return err
	}
	history, err := r.replay(stream)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if stream, err = r.d.StreamLogs(ctx, &pb.StreamLogsRequest{Follow: true}); err != nil {
		return err
	}
	return r.live(stream, history)
}

// replay reads the history, up to its marker or the end of the stream, and hands it over
// in one piece. It returns how often each entry was in it.
func (r *logReader) replay(stream pb.DaemonService_StreamLogsClient) (map[string]int, error) {
	history := map[string]int{}
	var keys []string
	var fresh logLines
	var err error
	for {
		var res *pb.StreamLogsResponse
		if res, err = stream.Recv(); err != nil || res.GetReplayComplete() {
			break
		}
		e := res.GetEntry()
		if e == nil {
			continue
		}
		k := daemonlog.Key(e)
		history[k]++
		if history[k] <= r.seen.Count(k) {
			continue
		}
		keys = append(keys, k)
		if line := newLogLine(e); line != nil {
			fresh.push(line)
		}
	}
	for _, k := range keys {
		r.seen.Add(k)
	}
	r.mu.Lock()
	r.lines.add(fresh)
	r.mu.Unlock()
	if err == nil || errors.Is(err, io.EOF) {
		r.setPhase(logLive)
	}
	return history, err
}

// live reads new entries until the stream ends. again is what the stream repeats first.
func (r *logReader) live(stream pb.DaemonService_StreamLogsClient, again map[string]int) error {
	for {
		res, err := stream.Recv()
		if err != nil {
			return err
		}
		e := res.GetEntry()
		if e == nil {
			continue
		}
		k := daemonlog.Key(e)
		if again[k] > 0 {
			again[k]--
			continue
		}
		again = nil // the history has ended: this entry and all after it are new
		r.seen.Add(k)
		if line := newLogLine(e); line != nil {
			r.mu.Lock()
			r.lines.push(line)
			r.wakeSoon()
			r.mu.Unlock()
		}
	}
}

func (r *logReader) setPhase(phase logPhase) {
	r.mu.Lock()
	r.phase = phase
	r.mu.Unlock()
	r.wake()
}

// wakeSoon has what is read from now on taken together. It is called with mu held.
func (r *logReader) wakeSoon() {
	if !r.waking {
		r.waking = true
		time.AfterFunc(logUpdateEvery, r.wake)
	}
}

// take hands over what was read since the last time.
func (r *logReader) take() (logLines, logPhase) {
	r.mu.Lock()
	defer r.mu.Unlock()
	lines := r.lines
	r.lines, r.waking = logLines{}, false
	return lines, r.phase
}

// logText is the shown lines as text, to paste when asking for help. Times are UTC, as in
// the report of the checks: the zone would say roughly where the person is.
func (a *app) logText() string {
	st := &a.logs
	lines := st.shown()
	var b strings.Builder
	what := ""
	if st.problems {
		what = ", only warnings and errors"
	}
	service := "unknown"
	if v := a.status.GetVersion(); v != "" {
		service = versionLabel(v)
	}
	fmt.Fprintf(&b, "Masir log: %s%s, times in UTC\n", plural(len(lines), "line"), what)
	fmt.Fprintf(&b, "App %s · background service %s · %s/%s\n\n", versionLabel(a.version), service, runtime.GOOS, runtime.GOARCH)
	for _, l := range lines {
		fmt.Fprintf(&b, "%s [%s] %s\n", l.at.UTC().Format("2006-01-02 15:04:05"), strings.ToLower(l.level.String()), strings.ReplaceAll(l.text, "\n", "\n    "))
	}
	return b.String()
}
