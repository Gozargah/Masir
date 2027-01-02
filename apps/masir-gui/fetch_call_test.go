package main

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// slowDaemon answers a fetch as the real one does: cancelled with its caller, or with what
// it says at its own limit.
type slowDaemon struct {
	*localDaemon
	said      string
	cancelled int
	waits     []time.Duration // what each caller allows
}

func (d *slowDaemon) fetch(ctx context.Context) error {
	if end, ok := ctx.Deadline(); ok {
		d.waits = append(d.waits, time.Until(end).Round(time.Second))
	}
	if ctx.Err() != nil {
		d.cancelled++
		return status.FromContextError(ctx.Err()).Err()
	}
	return status.Error(codes.DeadlineExceeded, d.said)
}

func (d *slowDaemon) AddSubscription(ctx context.Context, _ *pb.AddSubscriptionRequest, _ ...grpc.CallOption) (*pb.AddSubscriptionResponse, error) {
	return nil, d.fetch(ctx)
}
func (d *slowDaemon) AlterSubscription(ctx context.Context, _ *pb.AlterSubscriptionRequest, _ ...grpc.CallOption) (*pb.AlterSubscriptionResponse, error) {
	return nil, d.fetch(ctx)
}
func (d *slowDaemon) UpdateSubscription(ctx context.Context, _ *pb.UpdateSubscriptionRequest, _ ...grpc.CallOption) (*pb.UpdateSubscriptionResponse, error) {
	return nil, d.fetch(ctx)
}
func (d *slowDaemon) ImportLocalConfigs(ctx context.Context, _ *pb.ImportLocalConfigsRequest, _ ...grpc.CallOption) (*pb.ImportLocalConfigsResponse, error) {
	return nil, d.fetch(ctx)
}

func newSlowApp(t *testing.T, said string) (*app, *slowDaemon) {
	t.Helper()
	a, local, _ := newLocalApp(t)
	d := &slowDaemon{localDaemon: local, said: said}
	a.d = d
	a.refreshUI()
	return a, d
}

func wantWait(t *testing.T, d *slowDaemon, want time.Duration) {
	t.Helper()
	if len(d.waits) != 1 || d.waits[0] < want-5*time.Second || d.waits[0] > want {
		t.Errorf("the app waits %v, want %s", d.waits, want)
	}
}

func TestCancellingAnImport(t *testing.T) {
	const link = "https://provider.example/sub"
	for _, how := range []string{"button", "leaving the page", "closing the panel"} {
		t.Run(how, func(t *testing.T) {
			a, d := newSlowApp(t, failure.NothingAdded)
			a.openPage(addSubscriptionPath)
			a.subURL = link
			a.refreshUI()
			tt := tester(a)
			release := held(a)
			before, listed := a.restHeight(), len(a.subscriptions.subscriptions)
			tt.Frame()
			if _, shown := tt.Find("Cancel"); shown {
				t.Fatal("there is nothing to cancel yet")
			}
			if err := tt.Click("Import Subscription"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if !a.subBusy || a.restHeight() != before {
				t.Fatalf("busy %v, height %.1f, was %.1f", a.subBusy, a.restHeight(), before)
			}
			switch how {
			case "button":
				if err := tt.Click("Cancel"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if _, ok := tt.Find("Import Subscription"); !ok || a.path != addSubscriptionPath || a.subURL != link {
					t.Errorf("the page isn't what it was: %s, %q, %q", a.path, a.subURL, tt.Texts())
				}
			case "leaving the page":
				a.goBack()
			case "closing the panel":
				a.resetForOpen()
				if !a.subBusy {
					t.Fatal("closing the panel cancelled it")
				}
				release()
				if d.cancelled != 0 || a.subBusy || len(a.notices) != 1 {
					t.Errorf("cancelled %d, busy %v, notices %q", d.cancelled, a.subBusy, a.notices)
				}
				return
			}
			if a.subBusy {
				t.Error("still busy")
			}
			// Another link is taken at once, and the old answer doesn't touch it.
			a.startImportSubscription("https://other.example/sub", "Other", 0)
			if len(a.notices) != 0 || a.subURL != "https://other.example/sub" {
				t.Errorf("the second link was refused: %q", a.notices)
			}
			a.addSubscription()
			release()
			if d.cancelled != 1 || a.subBusy || len(a.notices) != 0 || a.subURL != "https://other.example/sub" || len(a.subscriptions.subscriptions) != listed {
				t.Errorf("cancelled %d, busy %v, url %q, notices %q", d.cancelled, a.subBusy, a.subURL, a.notices)
			}
			if a.subError != "The provider didn't answer in 30 seconds. Nothing was added." {
				t.Errorf("the second import says %q", a.subError)
			}
		})
	}
}

func TestAnImportThatTimesOutSaysSoOnThePage(t *testing.T) {
	a, d := newSlowApp(t, failure.NothingAdded)
	a.openPage(addSubscriptionPath)
	a.subURL = "https://provider.example/sub"
	a.refreshUI()
	tt := tester(a)
	before, asked := a.restHeight(), float32(0)
	a.onHeight = func(h float32) { asked = h }
	a.addSubscription()
	a.refreshUI()
	tt.Frame()
	tt.Frame()
	wantWait(t, d, limits.Action+limits.Grace)
	message, ok := tt.Find("Subscription import error")
	if !ok || a.subBusy || len(a.notices) != 0 || a.subError != "The provider didn't answer in 30 seconds. Nothing was added." {
		t.Fatalf("busy %v, error %q, notices %q", a.subBusy, a.subError, a.notices)
	}
	if h := a.restHeight(); h < before || asked != 0 && asked != h || message.Y+message.H > h {
		t.Errorf("height %.1f, was %.1f, asked for %.1f; the message ends at %.1f", h, before, asked, message.Y+message.H)
	}
	a.startImportSubscription("https://other.example/sub", "", 0)
	if len(a.notices) != 0 || a.subError != "" {
		t.Errorf("the next link: %q, %q", a.notices, a.subError)
	}
}

func TestCancellingASave(t *testing.T) {
	a, d := newSlowApp(t, failure.AddressSilent)
	a.openSubscription("s1")
	a.openSubscriptionEdit()
	a.subscriptionPage.url = "https://new.example/sub"
	a.refreshUI()
	tt := tester(a)
	release := held(a)
	if err := tt.Click("Save changes"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.subscriptionPage.busy {
		t.Fatal("it isn't being saved")
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	release()
	tt.Frame()
	st := &a.subscriptionPage
	if d.cancelled != 1 || st.busy || st.err != "" || a.path != editSubscriptionPath || st.url != "https://new.example/sub" || len(a.notices) != 0 {
		t.Fatalf("cancelled %d, path %s, page %+v, notices %q", d.cancelled, a.path, st, a.notices)
	}
	// Once more, and this time the address doesn't answer.
	d.waits, a.async = nil, func(fn func()) { fn() }
	before := st.editHeight
	a.saveSubscription()
	tt.Frame()
	tt.Frame()
	wantWait(t, d, limits.Action+limits.Grace)
	if st.busy || !tt.HasText("The new address didn't answer. The old one is kept.") || len(a.notices) != 0 || st.editHeight <= before {
		t.Errorf("page %+v, was %.1f high, notices %q", st, before, a.notices)
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	if a.path != subscriptionDetailsPath {
		t.Errorf("with nothing to cancel it leaves the page, and is on %s", a.path)
	}
}

func TestCancellingARefresh(t *testing.T) {
	for _, page := range []pagePath{subscriptionsPath, subscriptionDetailsPath} {
		t.Run(string(page), func(t *testing.T) {
			a, d := newSlowApp(t, failure.ProviderSilent)
			if page == subscriptionsPath {
				a.openPage(page)
			} else {
				a.openSubscription("s1")
			}
			tt := tester(a)
			release := held(a)
			a.refreshSubscription("s1")
			a.refreshUI()
			tt.Frame()
			if err := tt.Click("Cancel refresh of marzban"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if a.path != page || a.subscriptionRefreshing["s1"] {
				t.Fatalf("on %s, refreshing %v", a.path, a.subscriptionRefreshing)
			}
			a.refreshSubscription("s1") // the old answer must not end this one
			second := a.refreshCalls["s1"]
			if second == nil {
				t.Fatal("a new refresh was refused")
			}
			release()
			tt.Frame()
			if d.cancelled != 1 || a.subscriptionRefreshing["s1"] || len(a.refreshCalls) != 0 || len(a.subscriptions.servers) == 0 {
				t.Errorf("cancelled %d, refreshing %v", d.cancelled, a.subscriptionRefreshing)
			}
			if _, shown := tt.Find("Cancel refresh of marzban"); shown {
				t.Error("there is still something to cancel")
			}
			const why = "The provider didn't answer in 30 seconds."
			if page == subscriptionsPath {
				if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != "Couldn't refresh marzban" || a.noticeByID[a.notices[0]].hint != why {
					t.Errorf("notices %q", a.notices)
				}
			} else if len(a.notices) != 0 || !tt.HasText(why) {
				t.Errorf("notices %q, page %q", a.notices, tt.Texts())
			}
		})
	}
}

func TestLinksThatTakeTooLong(t *testing.T) {
	a, d := newSlowApp(t, failure.LinksUnread)
	a.openPage(addSubscriptionPath)
	a.importServers("vless://x")
	wantWait(t, d, limits.Links+limits.Grace)
	if a.configBusy || a.configError != "Couldn't read these links." || len(a.notices) != 0 {
		t.Errorf("busy %v, error %q, notices %q", a.configBusy, a.configError, a.notices)
	}
	d.said = "context deadline exceeded" // the app's own limit, with a daemon that says nothing
	a.importServers("vless://x")
	if a.configError != "Couldn't read these links." {
		t.Errorf("error %q", a.configError)
	}
}
