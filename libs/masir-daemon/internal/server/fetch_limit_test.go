package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A long apply holds the state lock. What an import, an edit or a refresh saved meanwhile
// must still be answered, events and all, or the client calls it failed.
func TestWhatIsSavedIsAnsweredDuringALongApply(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[" + trojan("one.example.com") + "]"))
	}))
	defer provider.Close()
	s := analyticsServer(t)
	ctx, intercept := context.Background(), s.UnaryInterceptor()
	s.mu.Lock()
	unlock := time.AfterFunc(20*time.Second, s.mu.Unlock) // or a failure would hang
	defer func() {
		if unlock.Stop() {
			s.mu.Unlock()
		}
	}()
	began, id, other := time.Now(), "", provider.URL+"/other"
	for _, call := range []struct {
		method string
		handle func(context.Context) (any, error)
	}{
		{"AddSubscription", func(ctx context.Context) (any, error) {
			r, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: provider.URL})
			id = r.GetSubscription().GetId()
			return r, err
		}},
		{"AlterSubscription", func(ctx context.Context) (any, error) {
			return s.AlterSubscription(ctx, &pb.AlterSubscriptionRequest{Id: id, Url: &other})
		}},
		{"UpdateSubscription", func(ctx context.Context) (any, error) {
			return s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: id})
		}},
	} {
		if _, err := intercept(ctx, nil, &grpc.UnaryServerInfo{FullMethod: rpcMethodPrefix + call.method}, func(ctx context.Context, _ any) (any, error) { return call.handle(ctx) }); err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the answers waited for the lock: %s", took)
	}
	if got, err := s.subs.Get(id); err != nil || got.URL != other {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestWhatASilentProviderIsCalled(t *testing.T) {
	for said, want := range map[string]string{
		failure.NothingAdded:   "The provider didn't answer in 30 seconds. Nothing was added.",
		failure.AddressSilent:  "The new address didn't answer. The old one is kept.",
		failure.ProviderSilent: "The provider didn't answer in 30 seconds.",
	} {
		err := fetchStatus(subs.ErrSilent, said)
		if status.Code(err) != codes.DeadlineExceeded || failure.Hint(err, "") != want {
			t.Errorf("%v reads %q", err, failure.Hint(err, ""))
		}
	}
	if err := fetchStatus(subs.ErrFetch, failure.NothingAdded); status.Code(err) != codes.Unavailable {
		t.Errorf("%v", err)
	}
}

func TestLinksThatTakeTooLongAreNotAdded(t *testing.T) {
	old := linkTimeout
	linkTimeout = time.Nanosecond
	t.Cleanup(func() { linkTimeout = old })
	s := newTestServer(t)
	for _, text := range []string{"trojan://x@one.example.com:443#One", trojan("one.example.com")} {
		_, err := s.ImportLocalConfigs(context.Background(), &pb.ImportLocalConfigsRequest{Text: text})
		if status.Code(err) != codes.DeadlineExceeded || failure.Hint(err, "") != "Couldn't read these links." {
			t.Errorf("%.10s: %v", text, err)
		}
	}
	if all, err := s.subs.List(); err != nil || len(all) != 0 {
		t.Errorf("%v, %v", all, err)
	}
}

// A provider that is away ends a setup, and the message names it and no other.
func TestASetupNamesTheSubscriptionThatFailed(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	before := everything(t, s)
	p.set("/two-token")
	_, err := tryApply(s, setupDoc(t, p))
	got := setupProblems(err)
	if len(got) != 2 || got[0] != "SETUP_FETCH_FAILED" || !strings.HasPrefix(got[1], "Two") {
		t.Errorf("%v: %q", err, got)
	}
	same(t, before, everything(t, s))
}

// An apply that panics leaves the state lock held, so nothing that changes the state would
// ever be answered again. The daemon hears of it even when the client has its answer, and can
// still stop in order, without that lock.
func TestALatePanicUnderTheStateLock(t *testing.T) {
	s, ctx := newTestServer(t), context.Background()
	got := make(chan string, 1)
	s.PanicsTo(func(_ context.Context, where string, value any) { got <- fmt.Sprint(where, ": ", value) })
	boot(ctx, t, s, s.dir)
	id, _ := addSub(t, s, "One")
	release := make(chan struct{})
	s.subs.OnChange = func(context.Context) {
		s.mu.Lock()
		<-release
		panic("boom")
	}
	if _, err := s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case r := <-got:
		if r != "subscription apply: boom" {
			t.Errorf("recorded %q", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nobody heard of it")
	}
	defer s.mu.Unlock()
	stopped := make(chan struct{})
	go func() { s.BeginShutdown(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(8 * time.Second): // before the guard ends the process
		t.Error("the shutdown waits for the state lock")
	}
}
