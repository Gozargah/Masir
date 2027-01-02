package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// silentProviderDaemon is a daemon whose provider never answers: it says so at its limit.
type silentProviderDaemon struct {
	pb.DaemonServiceClient
	wait time.Duration // what the command allowed
}

func (d *silentProviderDaemon) end(ctx context.Context, said string) error {
	if at, ok := ctx.Deadline(); ok {
		d.wait = time.Until(at)
	}
	return status.Error(codes.DeadlineExceeded, said)
}
func (d *silentProviderDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{{Id: "s1", Name: "Work", Url: "https://p.example/old", ConfigCount: 2}}}, nil
}
func (d *silentProviderDaemon) AddSubscription(ctx context.Context, _ *pb.AddSubscriptionRequest, _ ...grpc.CallOption) (*pb.AddSubscriptionResponse, error) {
	return nil, d.end(ctx, failure.NothingAdded)
}
func (d *silentProviderDaemon) AlterSubscription(ctx context.Context, _ *pb.AlterSubscriptionRequest, _ ...grpc.CallOption) (*pb.AlterSubscriptionResponse, error) {
	return nil, d.end(ctx, failure.AddressSilent)
}
func (d *silentProviderDaemon) UpdateSubscription(ctx context.Context, _ *pb.UpdateSubscriptionRequest, _ ...grpc.CallOption) (*pb.UpdateSubscriptionResponse, error) {
	return nil, d.end(ctx, failure.ProviderSilent)
}
func (d *silentProviderDaemon) ImportLocalConfigs(ctx context.Context, _ *pb.ImportLocalConfigsRequest, _ ...grpc.CallOption) (*pb.ImportLocalConfigsResponse, error) {
	return nil, d.end(ctx, failure.LinksUnread)
}

func TestWhatASilentProviderReads(t *testing.T) {
	for _, tc := range []struct {
		argv  []string
		limit time.Duration
		want  []string
	}{
		{[]string{"sub", "add", "https://p.example/new"}, limits.Action, []string{"Couldn't add the subscription. The provider didn't answer in 30 seconds. Nothing was added."}},
		{[]string{"sub", "edit", "Work", "--url", "https://p.example/new"}, limits.Action, []string{"The new address didn't answer. The old one is kept."}},
		{[]string{"sub", "update", "Work"}, limits.Action, []string{`Couldn't refresh "Work".`, "The provider didn't answer in 30 seconds.", "saved servers are still available"}},
		{[]string{"server", "add", "vless://x"}, limits.Links, []string{"Couldn't read these links."}},
	} {
		d := &silentProviderDaemon{}
		_, diagnostic, code := runJSONCommand(t, d, tc.argv...)
		if code != 1 || strings.Contains(diagnostic, "old address") {
			t.Errorf("%q: exit %d:\n%s", tc.argv, code, diagnostic)
		}
		contains(t, strings.Join(strings.Fields(diagnostic), " "), tc.want...)
		if want := tc.limit + limits.Grace; d.wait > want || d.wait < want-5*time.Second {
			t.Errorf("%q waits %s, want %s", tc.argv, d.wait, want)
		}
	}
}

// slowSetupDaemon takes longer than apply stays quiet.
type slowSetupDaemon struct{ *setupDaemon }

func (d slowSetupDaemon) ApplySetup(ctx context.Context, req *pb.ApplySetupRequest, o ...grpc.CallOption) (*pb.ApplySetupResponse, error) {
	time.Sleep(200 * time.Millisecond)
	return d.setupDaemon.ApplySetup(ctx, req, o...)
}

func TestALongApplySaysItIsStillAtWork(t *testing.T) {
	old := applyNotice
	t.Cleanup(func() { applyNotice = old })
	if old != time.Minute {
		t.Errorf("it is quiet for %s", old)
	}
	applyNotice = 20 * time.Millisecond
	for _, tc := range []struct {
		argv []string
		want string
	}{{nil, "Still applying the setup…\n"}, {[]string{"--dry-run"}, "Still checking the setup…\n"}, {[]string{"--json"}, ""}} {
		path := setupFile(t)
		if _, diagnostic, code := runJSONCommand(t, slowSetupDaemon{&setupDaemon{}}, append([]string{"apply", path}, tc.argv...)...); code != 0 || diagnostic != tc.want {
			t.Errorf("%q: exit %d, %q", tc.argv, code, diagnostic)
		}
	}
	applyNotice = old
	if _, diagnostic, _ := runSetup(t, &setupDaemon{}); diagnostic != "" {
		t.Errorf("a quick one says %q", diagnostic)
	}
}

func TestApplyNamesWhoDidntAnswer(t *testing.T) {
	err := setupErr(t, codes.Unavailable, "SETUP_FETCH_FAILED", &errdetails.BadRequest_FieldViolation{Field: "Work", Description: failure.ProviderSilent})
	_, diagnostic, code := runSetup(t, &setupDaemon{err: err})
	if code != exitSetupFetch {
		t.Errorf("exit %d", code)
	}
	contains(t, diagnostic, `"Work": The provider didn't answer in 30 seconds.`, "Nothing was changed.")
}
