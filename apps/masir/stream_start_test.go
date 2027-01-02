package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// muteDaemon opens streams and sends nothing more than history.
type muteDaemon struct {
	pb.DaemonServiceClient
	marker  bool     // it says it marks the end of a replay, and never gets there
	history []string // what a log stream brings before it goes silent
}

func (d *muteDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{LogReplayMarker: d.marker}}, nil
}

func (d *muteDaemon) WatchUpdate(ctx context.Context, _ *pb.WatchUpdateRequest, _ ...grpc.CallOption) (pb.DaemonService_WatchUpdateClient, error) {
	return &muteUpdateStream{ctx: ctx}, nil
}

func (d *muteDaemon) StreamLogs(ctx context.Context, _ *pb.StreamLogsRequest, _ ...grpc.CallOption) (pb.DaemonService_StreamLogsClient, error) {
	return &muteLogStream{ctx: ctx, history: d.history}, nil
}

type muteUpdateStream struct {
	grpc.ClientStream
	ctx context.Context
}

func (s *muteUpdateStream) Recv() (*pb.WatchUpdateResponse, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

type muteLogStream struct {
	grpc.ClientStream
	ctx     context.Context
	history []string
}

func (s *muteLogStream) Recv() (*pb.StreamLogsResponse, error) {
	if len(s.history) > 0 {
		e := &pb.LogEntry{TimestampMs: time.Now().UnixMilli(), Level: "info", Message: s.history[0]}
		s.history = s.history[1:]
		return &pb.StreamLogsResponse{Entry: e}, nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func muteCLI(t *testing.T, d *muteDaemon) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AppData", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	alive, dial, client, limit := daemonAliveFn, daemonDial, cachedClient, streamStartLimit
	t.Cleanup(func() { daemonAliveFn, daemonDial, cachedClient, streamStartLimit = alive, dial, client, limit })
	daemonAliveFn = func() bool { return true }
	daemonDial = func() (pb.DaemonServiceClient, error) { return d, nil }
	cachedClient = d
	streamStartLimit = 100 * time.Millisecond
}

func TestUpdateStreamsThatBringNothingEnd(t *testing.T) {
	muteCLI(t, &muteDaemon{})
	masir := pb.UpdateTarget_UPDATE_TARGET_MASIR
	for name, call := range map[string]func() error{
		"status": func() error { return watchStatusTarget(masir) },
		"job":    func() error { _, err := currentJob(masir); return err },
		"follow": func() error { return watchUpdate(masir) },
	} {
		soon(t, func() {
			if _, err := captureCommandOutput(t, call); !errors.Is(err, errDaemonSilent) {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}

// A history that stops coming ends `masir logs`, which shows what did come.
func TestAHistoryThatNeverEndsIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		marker bool
		follow string
	}{
		"history":                 {false, "false"},
		"history, then following": {false, "true"},
		"marked replay":           {true, "true"},
		"marking daemon, history": {true, "false"},
	} {
		t.Run(name, func(t *testing.T) {
			muteCLI(t, &muteDaemon{marker: tc.marker, history: []string{"one line"}})
			var out string
			var err error
			soon(t, func() {
				out, err = captureCommandOutput(t, func() error {
					return cmdLogs(args{flags: map[string][]string{"follow": {tc.follow}}})
				})
			})
			if !errors.Is(err, errDaemonSilent) {
				t.Fatalf("err = %v, output %q", err, out)
			}
			if !strings.Contains(ui.StripANSI(out), "one line") {
				t.Errorf("what arrived isn't shown: %q", out)
			}
		})
	}
}
