package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdDoctor gathers what the daemon reports, then runs the read-only checks.
// Nothing here changes state: every problem comes back as a suggested command.
func cmdDoctor(a args) error {
	env := doctor.Env{CLIVersion: version}
	if c, ok := runningDaemon(); ok {
		env.DaemonRunning = true
		ctx, cancel := rpc()
		defer cancel()
		if res, err := c.GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
			// The socket answered but the status call did not: keep that as an
			// unknown state instead of pretending the daemon is healthy.
			env.StatusError = err.Error()
		} else if st := res.GetStatus(); st != nil {
			env.DaemonVersion = st.GetVersion()
			env.XrayVersion = st.GetXrayVersion()
			env.XrayRunning = st.GetXrayRunning()
			env.TunRunning = st.GetTunRunning()
			env.ProxyAddress = st.GetProxyAddress()
			env.LastError = st.GetLastError()
			if s := st.GetSettings(); s != nil {
				env.TunGateway = s.GetTunGateway()
				env.Power = s.GetPower()
				env.AlwaysOnProxy = s.GetAlwaysOnProxy()
			}
		} else {
			env.StatusError = "the status reply was empty"
		}
		if env.StatusError == "" {
			starts, err := xrayStartTimes(ctx, c)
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
		env.ProxyAddress = configuredProxyAddress()
	}
	reports := doctor.Run(appCtx, env)
	worst := doctor.Worst(reports)
	if a.boolean("json", false) {
		type row struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Group  string `json:"group"`
			State  string `json:"state"`
			Detail string `json:"detail"`
			Fix    string `json:"fix,omitempty"`
		}
		rows := make([]row, 0, len(reports))
		for _, r := range reports {
			rows = append(rows, row{r.ID, r.Title, r.Group, r.State.String(), r.Detail, r.Fix})
		}
		out := map[string]any{"version": version, "worst": worst.String(), "checks": rows}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
	} else {
		label := "v" + version
		if version == "" || version == "dev" {
			label = "dev build"
		}
		printDoctor(reports, a.boolean("verbose", false), label)
	}
	switch worst {
	case doctor.Fail:
		exitStatus = 2
	case doctor.Warn:
		exitStatus = 1
	}
	return nil
}

// xrayStartTimes reads the daemon's own record of Xray starts from its log
// history. The daemon logs each start with a timestamp, so the count does not
// depend on Xray's own log level or on the service journal being readable.
func xrayStartTimes(ctx context.Context, c pb.DaemonServiceClient) ([]time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stream, err := c.StreamLogs(ctx, &pb.StreamLogsRequest{MinLevel: "info"})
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

// configuredProxyAddress reads the saved settings, for the case where the
// daemon is down and cannot report its address. The read is bounded: a home
// directory on a hung mount must not stall the whole command before the checks
// even start.
func configuredProxyAddress() string {
	done := make(chan string, 1)
	go func() { done <- readConfiguredProxyAddress() }()
	select {
	case addr := <-done:
		return addr
	case <-time.After(500 * time.Millisecond):
		return ""
	}
}

func readConfiguredProxyAddress() string {
	dir, err := paths.ConfigDirNoCreate()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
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
