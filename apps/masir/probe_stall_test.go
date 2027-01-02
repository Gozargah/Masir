package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// silentTestStream reports first, if there is one, and then nothing until it is ended.
type silentTestStream struct {
	grpc.ClientStream
	ctx   context.Context
	first string
}

func (s *silentTestStream) Recv() (*pb.TestSubscriptionLatencyResponse, error) {
	if id := s.first; id != "" {
		s.first = ""
		return &pb.TestSubscriptionLatencyResponse{ConfigId: id, Result: &pb.LatencyResult{LatencyMs: 42}}, nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

type silentTestDaemon struct {
	*jsonCommandDaemon
	asked int
}

func (d *silentTestDaemon) TestSubscriptionLatency(ctx context.Context, _ *pb.TestSubscriptionLatencyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.TestSubscriptionLatencyResponse], error) {
	d.asked++
	return &silentTestStream{ctx: ctx, first: "cfg1"}, nil
}

// soon fails the test when call is still waiting long after its limit.
func soon(t *testing.T, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for a program that never answers")
	}
}

func shortStall(t *testing.T, d time.Duration) {
	old := probeStallLimit
	t.Cleanup(func() { probeStallLimit = old })
	probeStallLimit = d
}

// A test run that stops bringing results ends, with what arrived, and no other subscription
// is asked.
func TestSubTestEndsWhenTheTestStopsAnswering(t *testing.T) {
	shortStall(t, 200*time.Millisecond)
	configs := []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Germany"}, {Id: "cfg2", Name: "Japan"}}
	d := &silentTestDaemon{jsonCommandDaemon: &jsonCommandDaemon{
		subs: []*pb.Subscription{{Id: "s1", Name: "Home", Configs: configs}, {Id: "s2", Name: "Work", Configs: configs}},
	}}
	var out, diagnostic string
	var code int
	soon(t, func() { out, diagnostic, code = runJSONCommand(t, d, "sub", "test", "--json") })
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 {
		t.Errorf("stdout = %q (%v), want the result that arrived", out, err)
	}
	if code != 1 || !strings.Contains(diagnostic, "The test stopped answering") {
		t.Errorf("exit %d, stderr = %q", code, diagnostic)
	}
	if d.asked != 1 {
		t.Errorf("asked for %d subscriptions", d.asked)
	}
}

// A test that waits its turn behind others isn't stalled while results keep coming.
func TestAWaitingTestIsNotStalledWhileOthersProgress(t *testing.T) {
	shortStall(t, 300*time.Millisecond)
	var run probeRun
	ctx, stop := run.watch(context.Background())
	defer stop()
	for range 8 { // others come back, over more than the limit
		time.Sleep(100 * time.Millisecond)
		run.last.Store(time.Now().UnixNano())
	}
	if err := context.Cause(ctx); err != nil {
		t.Fatalf("stalled while others came back: %v", err)
	}
	soon(t, func() { <-ctx.Done() })
	if err := context.Cause(ctx); !errors.Is(err, errTestStopped) {
		t.Fatalf("cause = %v", err)
	}
}

// The picker's rows stop spinning when no test answers.
func TestProberRowsStopWhenNothingAnswers(t *testing.T) {
	shortStall(t, 200*time.Millisecond)
	f := newFakeDaemon()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &prober{c: f, ctx: ctx, inflight: map[string]inflight{}, results: map[string]string{},
		responded: map[string]bool{}, visible: map[string]bool{}, sem: make(chan struct{}, probeWorkers)}
	p.picker = ui.NewPicker(ui.PickParams{Message: "x"})
	p.onVisible([]string{"s/a"})
	eventually(t, "the row to stop", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.inflight) == 0 && strings.Contains(p.results["s/a"], "no answer")
	})
}

// "Use the fastest" ends too, and says why when nothing answered at all.
func TestFastestEndsWhenTheTestStopsAnswering(t *testing.T) {
	shortStall(t, 200*time.Millisecond)
	old := cachedClient
	t.Cleanup(func() { cachedClient = old })
	f := newFakeDaemon()
	cachedClient = f
	all := []subNodes{{sub: &pb.Subscription{Id: "s"}, configs: []*pb.SubscriptionConfig{{Id: "a", Name: "Germany"}}}}
	soon(t, func() {
		if _, err := fastest(all, true); !errors.Is(err, errTestStopped) {
			t.Errorf("fastest = %v", err)
		}
	})
}
