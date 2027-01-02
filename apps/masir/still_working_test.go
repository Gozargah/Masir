package main

import (
	"context"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// slowDaemon takes its time over each change, and gives one up when its caller leaves.
type slowDaemon struct {
	*connectDaemon
	takes     time.Duration
	started   func() // as a change begins to wait
	deadlines int    // changes that came with a deadline
}

func (f *slowDaemon) wait(ctx context.Context) error {
	if _, ok := ctx.Deadline(); ok {
		f.deadlines++
	}
	if f.started != nil {
		f.started()
	}
	select {
	case <-time.After(f.takes):
		return nil
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
}

func (f *slowDaemon) SetPower(ctx context.Context, r *pb.SetPowerRequest, _ ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.connectDaemon.SetPower(ctx, r)
}

func (f *slowDaemon) SetTunEnabled(ctx context.Context, r *pb.SetTunEnabledRequest, _ ...grpc.CallOption) (*pb.SetTunEnabledResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.connectDaemon.SetTunEnabled(ctx, r)
}

func (f *slowDaemon) SelectConfig(ctx context.Context, _ *pb.SelectConfigRequest, _ ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, "use")
	return &pb.SelectConfigResponse{}, nil
}

func (f *slowDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{
		{Id: "sub", Configs: []*pb.SubscriptionConfig{{Id: "cfg", Name: "Germany"}}},
	}}, nil
}

// setupSlow makes each change take so long, and masir say so after a moment.
func setupSlow(t *testing.T, takes, saysAfter time.Duration) *slowDaemon {
	t.Helper()
	f := &slowDaemon{connectDaemon: setupConnect(t, session{}), takes: takes}
	after, ctx := stillWorkingAfter, appCtx
	t.Cleanup(func() { stillWorkingAfter, appCtx = after, ctx })
	stillWorkingAfter = saysAfter
	cachedClient = f
	return f
}

var changingCommands = []struct {
	name string
	argv []string
	want []string // what the daemon did
}{
	{"connect", []string{"connect"}, []string{"power", "tun"}},
	{"disconnect", []string{"disconnect"}, []string{"power"}},
	{"use", []string{"use", "cfg"}, []string{"use"}},
}

func TestALongChangeIsWaitedForAndSaidOnce(t *testing.T) {
	for _, tc := range changingCommands {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSlow(t, 60*time.Millisecond, 15*time.Millisecond)
			out, code := runCLI(t, tc.argv...)
			if code != 0 || strings.Join(f.calls, " ") != strings.Join(tc.want, " ") {
				t.Errorf("exit %d, the daemon did %v, want %v:\n%s", code, f.calls, tc.want, out)
			}
			if n := strings.Count(out, stillWorking); n != 1 {
				t.Errorf("said %d times that the daemon is still working, want once:\n%s", n, out)
			}
			if f.deadlines != 0 {
				t.Errorf("%d changes had a deadline: the daemon would drop them while they wait", f.deadlines)
			}
		})
	}
}

// Two calls that are quick enough each, and too long together.
func TestConnectIsOneWait(t *testing.T) {
	setupSlow(t, 80*time.Millisecond, 120*time.Millisecond)
	if out, code := runCLI(t, "connect"); code != 0 || strings.Count(out, stillWorking) != 1 {
		t.Errorf("exit %d, want the notice once:\n%s", code, out)
	}
}

func TestAQuickChangeSaysNothing(t *testing.T) {
	for _, tc := range changingCommands {
		setupSlow(t, 0, time.Minute)
		if out, code := runCLI(t, tc.argv...); code != 0 || strings.Contains(out, "still") {
			t.Errorf("%s: exit %d, want nothing about a wait:\n%s", tc.name, code, out)
		}
	}
}

func TestCtrlCStopsWaitingAndSaysWhatMayFollow(t *testing.T) {
	for _, tc := range changingCommands {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSlow(t, time.Minute, time.Millisecond)
			ctx, quit := context.WithCancel(context.Background())
			appCtx = ctx
			f.started = func() { time.AfterFunc(50*time.Millisecond, quit) }
			out, code := runCLI(t, tc.argv...)
			if code != 130 {
				t.Errorf("exit %d, want 130", code)
			}
			if strings.Count(out, stoppedWaiting) != 1 || strings.Count(out, stillWorking) != 1 {
				t.Errorf("want both lines once:\n%s", out)
			}
			if strings.Contains(out, "Couldn't") || len(f.calls) != 0 {
				t.Errorf("the daemon did %v; a wait that was given up is no failure:\n%s", f.calls, out)
			}
		})
	}
}

// What the daemon refuses is a failure at once.
func TestARefusedChangeIsNotAWait(t *testing.T) {
	f := setupSlow(t, 0, time.Minute)
	cachedClient = refusingDaemon{f}
	out, code := runCLI(t, "connect")
	if code != 1 || !strings.Contains(out, "Couldn't turn masir on") || strings.Contains(out, "waiting") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

type refusingDaemon struct{ *slowDaemon }

func (refusingDaemon) SetPower(context.Context, *pb.SetPowerRequest, ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	return nil, status.Error(codes.FailedPrecondition, "no server is selected")
}

// With --json both outputs belong to the program that reads them.
func TestALongChangeIsSilentInJSON(t *testing.T) {
	f := setupSlow(t, 60*time.Millisecond, 10*time.Millisecond)
	out, diagnostic, code := runJSONCommand(t, f, "use", "cfg", "--json")
	if code != 0 || diagnostic != "" || strings.Contains(out, "still") || f.deadlines != 0 {
		t.Errorf("exit %d, %d deadlines, stdout %q, stderr %q", code, f.deadlines, out, diagnostic)
	}
}
