package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Source is what each program brings to a run of the checks: which one it is,
// its own version, and its way to the daemon.
type Source struct {
	Client  Client
	Version string
	// Daemon returns a client when a daemon answers. It must never start one: a
	// daemon that is down is a finding, not something to repair here.
	Daemon func() (pb.DaemonServiceClient, bool)
	// Timeout bounds the wait for the daemon's status, which it answers only between
	// changes; zero leaves it to the context. Its log has a bound of its own.
	Timeout time.Duration
	// CallOptions go with every call to the daemon.
	CallOptions []grpc.CallOption
	// ConfigDir finds the person's Masir settings; nil is the usual place.
	ConfigDir func() (string, error)
}

// Bounds of the parts of Gather that are worth less than a quick answer.
const (
	logsTimeout     = 2 * time.Second
	settingsTimeout = 500 * time.Millisecond
)

// Gather reads what the daemon knows, for the checks to judge. It changes
// nothing. A socket that answers but fails its status call stays an unknown state
// instead of pretending the daemon is healthy; a daemon that is down leaves only
// the saved proxy port to test.
func Gather(ctx context.Context, src Source) Env {
	env := Env{Client: src.Client, ClientVersion: src.Version}
	if c, ok := src.Daemon(); ok {
		env.DaemonRunning = true
		sctx := ctx
		if src.Timeout > 0 {
			var cancel context.CancelFunc
			sctx, cancel = context.WithTimeout(ctx, src.Timeout)
			defer cancel()
		}
		if res, err := c.GetStatus(sctx, &pb.GetStatusRequest{}, src.CallOptions...); src.Timeout > 0 && status.Code(err) == codes.DeadlineExceeded {
			env.StatusError = fmt.Sprintf("no answer within %s", src.Timeout)
		} else if err != nil {
			env.StatusError = err.Error()
		} else if st := res.GetStatus(); st != nil {
			env.readStatus(st)
		} else {
			env.StatusError = "the status reply was empty"
		}
		if env.StatusError == "" {
			starts, err := xrayStartTimes(ctx, c, src.CallOptions)
			if err != nil {
				env.LogsError = err.Error()
			} else {
				env.XrayStarts = starts
			}
		}
	}
	if env.ProxyAddress == "" {
		// The daemon is down, but the port it would bind is still worth testing:
		// that is exactly when another proxy can be holding it.
		dir := src.ConfigDir
		if dir == nil {
			dir = configDir
		}
		env.ProxyAddress = savedProxyAddress(dir)
	}
	return env
}

func (e *Env) readStatus(st *pb.Status) {
	e.DaemonVersion = st.GetVersion()
	e.XrayVersion = st.GetXrayVersion()
	e.XrayRunning = st.GetXrayRunning()
	e.TunRunning = st.GetTunRunning()
	e.ProxyAddress = st.GetProxyAddress()
	e.LastError = st.GetLastError()
	if s := st.GetSettings(); s != nil {
		e.TunGateway = s.GetTunGateway()
		e.Power = s.GetPower()
		e.AlwaysOnProxy = s.GetAlwaysOnProxy()
	}
}

// xrayStartTimes reads the daemon's own record of Xray starts from its log
// history. The daemon logs each start with a timestamp, so the count does not
// depend on Xray's own log level or on the service journal being readable.
func xrayStartTimes(ctx context.Context, c pb.DaemonServiceClient, opts []grpc.CallOption) ([]time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, logsTimeout)
	defer cancel()
	stream, err := c.StreamLogs(ctx, &pb.StreamLogsRequest{MinLevel: "info"}, opts...)
	if err != nil {
		return nil, err
	}
	var starts []time.Time
	for {
		res, err := stream.Recv()
		if err == io.EOF {
			return starts, nil
		}
		if err != nil {
			return nil, err
		}
		e := res.GetEntry()
		if e == nil || !strings.Contains(strings.ToLower(e.GetMessage()), "xray started") {
			continue
		}
		starts = append(starts, time.UnixMilli(e.GetTimestampMs()))
	}
}

// savedProxyAddress reads the saved settings, for the case where the daemon is
// down and cannot report its address. The read is bounded: a home directory on a
// hung mount must not stall the whole run before the checks even start.
func savedProxyAddress(dir func() (string, error)) string {
	read := readFile
	done := make(chan string, 1)
	go func() { done <- readSavedProxyAddress(dir, read) }()
	select {
	case addr := <-done:
		return addr
	case <-time.After(settingsTimeout):
		return ""
	}
}

func readSavedProxyAddress(configDir func() (string, error), read func(string) ([]byte, error)) string {
	dir, err := configDir()
	if err != nil {
		return ""
	}
	data, err := read(filepath.Join(dir, "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		ProxyPort int `json:"proxyPort"`
	}
	if json.Unmarshal(data, &s) != nil || s.ProxyPort <= 0 || s.ProxyPort > 65535 {
		return ""
	}
	return fmt.Sprintf("127.0.0.1:%d", s.ProxyPort)
}
