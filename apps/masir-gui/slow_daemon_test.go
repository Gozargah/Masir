package main

import (
	"context"
	"sync"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// mainLoop is the main thread of an app whose calls run beside it: what they post runs in
// until, on the test's own goroutine.
type mainLoop struct {
	t     *testing.T
	posts chan func()
	ended chan struct{}
}

func runBeside(t *testing.T, a *app) *mainLoop {
	l := &mainLoop{t: t, posts: make(chan func()), ended: make(chan struct{})}
	var calls sync.WaitGroup
	t.Cleanup(func() { // none outlives the test, which puts back the limits they read
		close(l.ended)
		calls.Wait()
	})
	a.async = func(fn func()) { calls.Go(fn) }
	a.post = func(fn func()) {
		done := make(chan struct{})
		select {
		case l.posts <- func() { fn(); close(done) }:
			<-done
		case <-l.ended:
		}
	}
	return l
}

func (l *mainLoop) until(what string, ok func() bool) {
	l.t.Helper()
	tooLong := time.After(10 * time.Second)
	for !ok() {
		select {
		case fn := <-l.posts:
			fn()
		case <-time.After(time.Millisecond):
		case <-tooLong:
			l.t.Fatalf("no sign of: %s", what)
		}
	}
}

// idle runs what is posted for d.
func (l *mainLoop) idle(d time.Duration) {
	end := time.Now().Add(d)
	l.until("time", func() bool { return time.Now().After(end) })
}

// heldDaemon answers a change, or a read, when the test says so.
type heldDaemon struct {
	*fakeDaemon
	came    chan context.Context // a change that came in
	answers chan error           // and its answer

	// A read waits while its gate isn't nil and isn't closed.
	statusGate, versionGate, listGate, rulesGate gate
}

type gate struct{ ch chan struct{} }

func (g gate) wait(ctx context.Context) error {
	if g.ch == nil {
		return nil
	}
	select {
	case <-g.ch:
		return nil
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
}

func shut() gate { return gate{make(chan struct{})} }

func newHeldDaemon() *heldDaemon {
	return &heldDaemon{fakeDaemon: ukServers(), came: make(chan context.Context, 4), answers: make(chan error, 4)}
}

func (f *heldDaemon) change(ctx context.Context) error {
	f.came <- ctx
	select {
	case err := <-f.answers:
		return err
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
}

func (f *heldDaemon) SetPower(ctx context.Context, r *pb.SetPowerRequest, _ ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	return &pb.SetPowerResponse{}, f.change(ctx)
}

func (f *heldDaemon) SelectConfig(ctx context.Context, r *pb.SelectConfigRequest, _ ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	return &pb.SelectConfigResponse{}, f.change(ctx)
}

func (f *heldDaemon) AddRouting(ctx context.Context, r *pb.AddRoutingRequest, _ ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	return &pb.AddRoutingResponse{}, f.change(ctx)
}

func (f *heldDaemon) UpdateSettings(ctx context.Context, r *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	return &pb.UpdateSettingsResponse{}, f.change(ctx)
}

func (f *heldDaemon) GetStatus(ctx context.Context, r *pb.GetStatusRequest, _ ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	if err := f.statusGate.wait(ctx); err != nil {
		return nil, err
	}
	return f.fakeDaemon.GetStatus(ctx, r)
}

func (f *heldDaemon) GetXrayVersion(ctx context.Context, _ *pb.GetXrayVersionRequest, _ ...grpc.CallOption) (*pb.GetXrayVersionResponse, error) {
	return &pb.GetXrayVersionResponse{}, f.versionGate.wait(ctx)
}

func (f *heldDaemon) ListSubscriptions(ctx context.Context, r *pb.ListSubscriptionsRequest, _ ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	if err := f.listGate.wait(ctx); err != nil {
		return nil, err
	}
	return f.fakeDaemon.ListSubscriptions(ctx, r)
}

func (f *heldDaemon) ListRoutingRules(ctx context.Context, r *pb.ListRoutingRulesRequest, _ ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	if err := f.rulesGate.wait(ctx); err != nil {
		return nil, err
	}
	return f.fakeDaemon.ListRoutingRules(ctx, r)
}
