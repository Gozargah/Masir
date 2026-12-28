package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// stuckDaemon accepts calls and never answers them, as one whose apply hangs.
type stuckDaemon struct{ pb.DaemonServiceClient }

func (stuckDaemon) GetStatus(ctx context.Context, _ *pb.GetStatusRequest, _ ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func TestAStuckDaemonIsReportedSoon(t *testing.T) {
	oldAlive, oldDial, oldTimeout := daemonAliveFn, daemonDial, statusTimeout
	t.Cleanup(func() { daemonAliveFn, daemonDial, statusTimeout = oldAlive, oldDial, oldTimeout })
	daemonAliveFn = func() bool { return true }
	daemonDial = func() (pb.DaemonServiceClient, error) { return stuckDaemon{}, nil }
	statusTimeout = 50 * time.Millisecond
	began := time.Now()

	out, diagnostic, code := runJSONCommand(t, nil, "status")
	for _, want := range []string{"is running, but it didn't answer", "masir logs", "masir daemon restart"} {
		if code != 1 || out != "" || !strings.Contains(diagnostic, want) {
			t.Errorf("status: exit %d, stdout %q, stderr lacks %q:\n%s", code, out, want, diagnostic)
		}
	}
	out, diagnostic, code = runJSONCommand(t, nil, "status", "--json")
	if code != 1 || out != "" || !json.Valid([]byte(diagnostic)) || !strings.Contains(diagnostic, "didn't answer") {
		t.Errorf("status --json: exit %d, stdout %q, stderr %q", code, out, diagnostic)
	}

	out, diagnostic, code = runJSONCommand(t, nil, "version")
	if code != 0 || out != "masir "+version+"\n" || diagnostic != "" {
		t.Errorf("version: exit %d, stdout %q, stderr %q", code, out, diagnostic)
	}
	var v map[string]string
	if out, _, code = runJSONCommand(t, nil, "version", "--json"); code != 0 || json.Unmarshal([]byte(out), &v) != nil || v["masir"] != version || v["daemon"] != "" {
		t.Errorf("version --json: exit %d, stdout %q", code, out)
	}

	env := gatherDoctorEnv()
	if !env.DaemonRunning || !strings.Contains(env.StatusError, "no answer within") {
		t.Errorf("doctor: running %v, status error %q", env.DaemonRunning, env.StatusError)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}
