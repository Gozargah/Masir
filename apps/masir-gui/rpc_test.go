package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type refreshDeadlineDaemon struct {
	pb.DaemonServiceClient
	contexts []context.Context
}

func (d *refreshDeadlineDaemon) ListSubscriptions(ctx context.Context, _ *pb.ListSubscriptionsRequest, _ ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	d.contexts = append(d.contexts, ctx)
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{{Id: "one"}, {Id: "two"}}}, nil
}

func (d *refreshDeadlineDaemon) GetSubscription(ctx context.Context, _ *pb.GetSubscriptionRequest, _ ...grpc.CallOption) (*pb.GetSubscriptionResponse, error) {
	d.contexts = append(d.contexts, ctx)
	return &pb.GetSubscriptionResponse{}, nil
}

func (d *refreshDeadlineDaemon) ListRoutingRules(ctx context.Context, _ *pb.ListRoutingRulesRequest, _ ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	d.contexts = append(d.contexts, ctx)
	return &pb.ListRoutingRulesResponse{}, nil
}

func TestRefreshListsSharesDeadline(t *testing.T) {
	d := &refreshDeadlineDaemon{}
	a := newApp(d, "")
	a.async = func(fn func()) { fn() }
	a.refreshUI()
	start := time.Now()
	a.refreshLists()
	if len(d.contexts) != 2 {
		t.Fatalf("got %d calls, want 2", len(d.contexts))
	}
	deadline, ok := d.contexts[0].Deadline()
	if !ok || deadline.Before(start.Add(limits.Local)) || deadline.After(time.Now().Add(limits.Local)) {
		t.Fatalf("unexpected refresh deadline %v", deadline)
	}
	for _, ctx := range d.contexts[1:] {
		if ctx != d.contexts[0] {
			t.Fatal("refresh calls did not share a context")
		}
	}
}

func TestCallRPCRetryAndDeadline(t *testing.T) {
	calls := 0
	var contexts []context.Context
	result, err := callRPC(func(ctx context.Context) (int, error) {
		calls++
		contexts = append(contexts, ctx)
		if calls < rpcAttempts {
			return 0, status.Error(codes.Unavailable, "connection error")
		}
		return 42, nil
	})
	if err != nil || result != 42 || calls != rpcAttempts {
		t.Fatalf("result=%d err=%v calls=%d", result, err, calls)
	}
	if deadline, ok := contexts[0].Deadline(); !ok || deadline.After(time.Now().Add(limits.Action)) {
		t.Fatalf("deadline %v, want one within limits.Action", deadline)
	}
	if contexts[0] != contexts[1] || contexts[1] != contexts[2] {
		t.Fatal("the attempts don't share one budget")
	}

	calls = 0
	_, err = callRPC(func(context.Context) (int, error) {
		calls++
		return 0, status.Error(codes.Unknown, "release lookup failed")
	})
	if status.Code(err) != codes.Unknown || calls != 1 {
		t.Fatalf("release error: err=%v calls=%d", err, calls)
	}
}

// What callRPC allows a call follows from what it is.
func TestCallRPCKnowsTheLimitOfACall(t *testing.T) {
	budget := func(call func(check func(context.Context))) (left time.Duration, limited bool) {
		call(func(ctx context.Context) {
			deadline, ok := ctx.Deadline()
			left, limited = time.Until(deadline), ok
		})
		return left, limited
	}
	for _, tc := range []struct {
		name string
		call func(check func(context.Context))
		want time.Duration // 0 for no limit
	}{
		{"a read", limitOf[*pb.GetSettingsResponse], limits.Local},
		{"a list", limitOf[*pb.ListRoutingRulesResponse], limits.Local},
		{"a copy of a server", limitOf[*pb.DuplicateConfigResponse], limits.Action},
		{"an update check", limitOf[*pb.CheckUpdateResponse], rpcTimeout},
		{"a server's edit", limitOf[*pb.AlterLocalConfigResponse], 0},
	} {
		left, limited := budget(tc.call)
		if limited != (tc.want > 0) || limited && (left > tc.want || left < tc.want-time.Second) {
			t.Errorf("%s: %v left, limited %v; want %v", tc.name, left, limited, tc.want)
		}
	}
}

func limitOf[T any](check func(context.Context)) {
	_, _ = callRPC(func(ctx context.Context) (T, error) {
		check(ctx)
		var zero T
		return zero, nil
	})
}

func TestCallRPCSaysBusyAtItsLimit(t *testing.T) {
	shortWaits(t)
	started, calls := time.Now(), 0
	_, err := callRPC(func(ctx context.Context) (*pb.DuplicateConfigResponse, error) {
		if calls++; calls < 2 {
			return nil, status.Error(codes.Unavailable, "connection error") // the retry has what is left
		}
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	})
	if hint := inlineHint(err, "another"); hint != "Masir is busy. Try again." {
		t.Errorf("it says %q (%v)", hint, err)
	}
	if took := time.Since(started); took > 10*actionLimit {
		t.Errorf("took %v of a budget of %v", took, actionLimit)
	}

	// A limit of the daemon's own, as of a fetch, isn't this one.
	_, err = callRPC(func(context.Context) (*pb.DuplicateConfigResponse, error) {
		return nil, status.Error(codes.DeadlineExceeded, "the provider took too long")
	})
	if hint := inlineHint(err, "another"); hint != "The request timed out. Try again." {
		t.Errorf("the daemon's timeout says %q", hint)
	}
}

func TestAnExplicitDeadlineIsNotCut(t *testing.T) {
	shortWaits(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	_, err := callRPCContext(ctx, func(got context.Context) (*pb.ListSubscriptionsResponse, error) {
		if deadline, _ := got.Deadline(); time.Until(deadline) < 59*time.Minute {
			t.Errorf("%v left of an hour", time.Until(deadline))
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCallRPCFollowsAChange(t *testing.T) {
	old, done := followChange, false
	t.Cleanup(func() { followChange = old })
	followChange = func() (context.Context, func()) { return context.Background(), func() { done = true } }
	limitOf[*pb.AlterLocalConfigResponse](func(context.Context) {
		if done {
			t.Error("done before the answer")
		}
	})
	if !done {
		t.Error("the change was never followed")
	}
}

func TestCallRPCContextStopsRetryOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := callRPCContext(ctx, func(context.Context) (int, error) {
		calls++
		cancel()
		return 0, status.Error(codes.Unavailable, "connection error")
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

type startupLatencyDaemon struct {
	*fakeDaemon
	unavailable bool
}

func (d *startupLatencyDaemon) ListSubscriptions(ctx context.Context, req *pb.ListSubscriptionsRequest, opts ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	if d.unavailable {
		return nil, status.Error(codes.Unavailable, "startup outage")
	}
	return d.fakeDaemon.ListSubscriptions(ctx, req, opts...)
}

func TestStartupRetriesLoadingSavedLatencyAtSameRevision(t *testing.T) {
	d := &startupLatencyDaemon{fakeDaemon: ukServers(), unavailable: true}
	a := newApp(d, "")
	a.async = func(fn func()) { fn() }
	a.refreshUI()
	a.applyStatus(d.status)

	d.unavailable = false
	a.applyStatus(d.status)
	if got := a.latency[serverKey{"s1", "c1"}]; got != 2048 {
		t.Fatalf("active latency after recovery = %d ms, want 2048 ms", got)
	}
}

// The daemon gives itself longer to write a share link than a read gets, so the app must not
// give up before the daemon's own answer.
func TestACallWaitsAtLeastAsLongAsTheDaemonTakes(t *testing.T) {
	if got := callLimit((*pb.GetConfigShareLinkResponse)(nil)); got != actionLimit {
		t.Errorf("a share link gets %v, want %v", got, actionLimit)
	}
	if got := callLimit((*pb.GetSettingsResponse)(nil)); got != readLimit {
		t.Errorf("a read gets %v, want %v", got, readLimit)
	}
	if got := callLimit((*pb.DuplicateConfigResponse)(nil)); got != actionLimit {
		t.Errorf("a change gets %v, want %v", got, actionLimit)
	}
}
