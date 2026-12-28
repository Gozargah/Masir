package doctor

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// fakeDaemon answers the two reads Gather makes. Any other call panics: gathering
// must not reach for anything that could change the daemon.
type fakeDaemon struct {
	pb.DaemonServiceClient
	status    *pb.Status
	statusErr error
	logs      []*pb.LogEntry
	logsErr   error
	options   int
	deadline  bool
}

func (f *fakeDaemon) GetStatus(ctx context.Context, _ *pb.GetStatusRequest, opts ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	f.options = len(opts)
	_, f.deadline = ctx.Deadline()
	return &pb.GetStatusResponse{Status: f.status}, f.statusErr
}

func (f *fakeDaemon) StreamLogs(_ context.Context, r *pb.StreamLogsRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.StreamLogsResponse], error) {
	if r.Follow {
		panic("following the log never ends")
	}
	return &fakeLogs{entries: f.logs}, f.logsErr
}

type fakeLogs struct {
	grpc.ClientStream
	entries []*pb.LogEntry
}

func (s *fakeLogs) Recv() (*pb.StreamLogsResponse, error) {
	if len(s.entries) == 0 {
		return nil, io.EOF
	}
	e := s.entries[0]
	s.entries = s.entries[1:]
	return &pb.StreamLogsResponse{Entry: e}, nil
}

func source(t *testing.T, client Client, f *fakeDaemon) Source {
	dir := t.TempDir()
	return Source{
		Client: client, Version: "0.2.0",
		Daemon:    func() (pb.DaemonServiceClient, bool) { return f, f != nil },
		ConfigDir: func() (string, error) { return dir, nil },
	}
}

func TestGatherReadsTheDaemon(t *testing.T) {
	started := time.UnixMilli(1_700_000_000_000)
	f := &fakeDaemon{
		status: &pb.Status{
			Version: "0.1.9", XrayVersion: "26.1.1", XrayRunning: true, TunRunning: true,
			ProxyAddress: "127.0.0.1:7890", LastError: "boom",
			Settings: &pb.Settings{TunGateway: "10.10.20.1/24", Power: true, AlwaysOnProxy: true},
		},
		logs: []*pb.LogEntry{
			{TimestampMs: started.UnixMilli(), Message: "Xray started"},
			{TimestampMs: 1, Message: "something else"},
		},
	}
	for _, client := range []Client{CLI, App} {
		src := source(t, client, f)
		src.Timeout = time.Minute
		src.CallOptions = []grpc.CallOption{grpc.WaitForReady(true)}
		env := Gather(context.Background(), src)
		if env.Client != client || env.ClientVersion != "0.2.0" || !env.DaemonRunning || env.DaemonVersion != "0.1.9" ||
			env.XrayVersion != "26.1.1" || !env.XrayRunning || !env.TunRunning || !env.Power || !env.AlwaysOnProxy ||
			env.TunGateway != "10.10.20.1/24" || env.ProxyAddress != "127.0.0.1:7890" || env.LastError != "boom" {
			t.Fatalf("env = %+v", env)
		}
		if len(env.XrayStarts) != 1 || !env.XrayStarts[0].Equal(started) || env.LogsError != "" {
			t.Fatalf("starts = %v (%q), want the one logged start", env.XrayStarts, env.LogsError)
		}
		if f.options != 1 || !f.deadline {
			t.Fatalf("the caller's options and timeout were dropped: %d options, deadline %v", f.options, f.deadline)
		}
		f.logs = []*pb.LogEntry{{TimestampMs: started.UnixMilli(), Message: "Xray started"}}
	}
}

func TestGatherKeepsUnknownStatesUnknown(t *testing.T) {
	env := Gather(context.Background(), source(t, App, &fakeDaemon{statusErr: errors.New("deadline")}))
	if !env.DaemonRunning || env.StatusError != "deadline" || env.XrayStarts != nil {
		t.Fatalf("failed status = %+v", env)
	}
	slow := source(t, App, &fakeDaemon{statusErr: status.FromContextError(context.DeadlineExceeded).Err()})
	slow.Timeout = 5 * time.Second
	if env = Gather(context.Background(), slow); env.StatusError != "no answer within 5s" {
		t.Fatalf("a status that never came = %+v", env)
	}
	env = Gather(context.Background(), source(t, App, &fakeDaemon{}))
	if env.StatusError == "" {
		t.Fatalf("an empty status passed for a healthy one: %+v", env)
	}
	env = Gather(context.Background(), source(t, App, &fakeDaemon{status: &pb.Status{}, logsErr: errors.New("no logs")}))
	if env.StatusError != "" || env.LogsError != "no logs" {
		t.Fatalf("failed logs = %+v", env)
	}
}

func TestGatherReadsTheSavedPortWhenNoDaemonAnswers(t *testing.T) {
	src := source(t, App, nil)
	dir, _ := src.ConfigDir()
	for body, want := range map[string]string{
		"":                    "",
		"{broken":             "",
		`{"proxyPort":0}`:     "",
		`{"proxyPort":70000}`: "",
		`{"proxyPort":7891}`:  "127.0.0.1:7891",
	} {
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if env := Gather(context.Background(), src); env.DaemonRunning || env.ProxyAddress != want {
			t.Errorf("settings %q = %+v, want address %q", body, env, want)
		}
		_ = os.Remove(filepath.Join(dir, "settings.json"))
	}
}
