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

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdDoctor gathers what the daemon reports, then runs the read-only checks.
// Nothing here changes state: every problem comes back as a suggested command.
func cmdDoctor(a args) error {
	verbose := a.boolean("all", false) || a.boolean("verbose", false)
	var reports []doctor.Report

	if a.boolean("json", false) {
		env := gatherDoctorEnv()
		reports = doctor.Run(appCtx, env)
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
		out := map[string]any{"version": version, "worst": doctor.Worst(reports).String(), "checks": rows}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return doctorExit(reports)
	}

	label := "v" + version
	if version == "" || version == "dev" {
		label = "dev build"
	}
	checks := doctor.Checks()
	view := newDoctorView(label, checks)
	env := gatherDoctorEnv()
	reports = doctor.RunChecks(appCtx, checks, env, func(i int, r doctor.Result) {
		view.record(i, r, verbose)
	})
	view.live.Stop()
	printDoctorFixes(reports)
	printDoctorSummary(reports, verbose)
	return doctorExit(reports)
}

// gatherDoctorEnv reads what the daemon knows. A socket that answers but fails
// its status call stays an unknown state instead of pretending the daemon is
// healthy; a daemon that is down leaves only the saved proxy port to test.
func gatherDoctorEnv() doctor.Env {
	env := doctor.Env{CLIVersion: version}
	if c, ok := runningDaemon(); ok {
		env.DaemonRunning = true
		if st, err := promptStatus(c); status.Code(err) == codes.DeadlineExceeded {
			env.StatusError = fmt.Sprintf("no answer within %s", statusTimeout)
		} else if err != nil {
			env.StatusError = err.Error()
		} else if st != nil {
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
			starts, err := xrayStartTimes(appCtx, c)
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
	return env
}

// doctorExit turns the worst result into the command's exit code: 2 for a
// problem, 1 for a warning, 0 when everything that ran passed.
func doctorExit(reports []doctor.Report) error {
	switch doctor.Worst(reports) {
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
