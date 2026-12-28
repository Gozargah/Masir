package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// retries runs the retry loop's ticks for d and returns the ticks that applied the state.
func retries(s *Server, d time.Duration) (tried []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for tick := 1; tick <= int(d/retryEvery); tick++ {
		if s.retryLocked(context.Background()) {
			tried = append(tried, tick)
		}
	}
	return tried
}

// Every retry of a config that can't start stops the one that runs and brings it back, which
// drops every connection. Those retries must become rare.
func TestRetriesBackOffWhileThePreviousConfigRuns(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	s.mu.Lock()
	next := s.state.Clone()
	port := busy.Addr().(*net.TCPAddr).Port
	if err := next.AddInbound("extra", []byte(fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, port))); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.state = next
	err = s.reconcileLocked(context.Background())
	s.mu.Unlock()
	if err == nil || !s.xray.Running() {
		t.Fatalf("setup: apply = %v, running = %v; want a failure and the previous config", err, s.xray.Running())
	}

	want := "[1 3 7 15 31 63 103 143 183 223]" // 15 s, doubling up to 10 minutes
	if got := fmt.Sprint(retries(s, time.Hour)); got != want {
		t.Fatalf("retried at ticks %s, want %s", got, want)
	}
	if !s.xray.Running() {
		t.Fatal("the previous config stopped")
	}

	// New subscription data may well start, so it is tried at once and then from 15 s again.
	before := s.routingGeneration
	busy.Close()
	s.subscriptionsChanged(context.Background())
	if s.lastErr != "" || s.routingGeneration == before {
		t.Fatalf("a change wasn't applied at once: %q", s.lastErr)
	}
	if got := retries(s, time.Hour); got != nil {
		t.Fatalf("retried at ticks %v after it worked", got)
	}
	s.recordApplyFailureLocked(context.Background(), "test", fmt.Errorf("failed"))
	if got := retries(s, retryEvery); len(got) != 1 {
		t.Fatal("a new failure waited out the old one's backoff")
	}
}

// What fails can change while the retries wait, as when one port is freed and another one is
// taken. The new problem is as young as any other, so it doesn't wait out the old one's pause.
func TestADifferentFailureStartsTheRetriesOver(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	// taken is the state with an inbound whose port another program holds.
	taken := func() store.State {
		t.Helper()
		busy, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = busy.Close() })
		next := s.state.Clone()
		if err := next.AddInbound("extra", []byte(fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, busy.Addr().(*net.TCPAddr).Port))); err != nil {
			t.Fatal(err)
		}
		return next
	}
	s.mu.Lock()
	first, second := taken(), taken()
	s.state = first
	err := s.reconcileLocked(context.Background())
	before := s.lastErr
	s.mu.Unlock()
	if err == nil || !s.xray.Running() {
		t.Fatalf("setup: apply = %v, running = %v; want a failure and the previous config", err, s.xray.Running())
	}
	if got := fmt.Sprint(retries(s, 15*retryEvery)); got != "[1 3 7 15]" {
		t.Fatalf("setup: retried at ticks %s", got)
	}

	s.mu.Lock()
	s.state = second
	s.mu.Unlock()
	// The pause of 16 ticks still runs. The retry after it finds the other failure.
	if got := fmt.Sprint(retries(s, 40*retryEvery)); got != "[16 17 19 23 31]" {
		t.Fatalf("retried at ticks %s, want 15 s after the new failure and then doubling", got)
	}
	if s.lastErr == before || !s.xray.Running() {
		t.Fatalf("failure = %q after %q, running = %v", s.lastErr, before, s.xray.Running())
	}

	// Xray names whichever of two taken ports it tried first, so one problem can alternate
	// between two failures. One that comes back is not new.
	s.mu.Lock()
	s.state = first
	s.mu.Unlock()
	if got := fmt.Sprint(retries(s, 40*retryEvery)); got != "[7 39]" {
		t.Fatalf("retried at ticks %s, want the pause to go on doubling for a failure that came back", got)
	}
	if s.lastErr != before {
		t.Fatalf("failure = %q, want %q again", s.lastErr, before)
	}
	s.mu.Lock()
	s.state = second
	s.mu.Unlock()
	if got := fmt.Sprint(retries(s, 45*retryEvery)); got != "[39]" {
		t.Fatalf("retried at ticks %s, want the longest pause to stay when the other failure came back too", got)
	}
	if s.lastErr == before {
		t.Fatalf("failure = %q, want the other one again", s.lastErr)
	}
}

// A subscription can refresh more often than the longest pause between retries. When it
// brings the same servers, the config that failed would fail again, and drop every
// connection for nothing. Other servers, or none, are still tried at once.
func TestARefreshRetriesOnlyForOtherServers(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()
	var body atomic.Value
	body.Store("[" + trojan("a.example.com") + "," + trojan("b.example.com") + "]")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body.Load().(string))) }))
	defer provider.Close()
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: provider.URL})
	if err != nil {
		t.Fatal(err)
	}
	subID := added.Subscription.Id
	on(t, s)

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s.mu.Lock()
	next := s.state.Clone()
	if err := next.AddInbound("extra", []byte(fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, busy.Addr().(*net.TCPAddr).Port))); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.state = next
	err = s.reconcileLocked(ctx)
	s.mu.Unlock()
	if err == nil || !s.xray.Running() {
		t.Fatalf("setup: apply = %v, running = %v; want a failure and the previous config", err, s.xray.Running())
	}

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	// open returns a check of whether a connection made now still works.
	open := func() (works func() bool) {
		t.Helper()
		conn, err := s.xray.Dial(ctx, "tcp", echo.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		works = func() bool {
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write([]byte("ping")); err != nil {
				return false
			}
			_, err := io.ReadFull(conn, make([]byte, 4))
			return err == nil
		}
		if !works() {
			t.Fatal("setup: the connection doesn't work")
		}
		return works
	}
	pause := func() int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.retryPause
	}

	// refresh runs the subscription's scheduled refresh, as if its interval had passed.
	applied := make(chan struct{}, 1)
	for _, hook := range []*func(context.Context){&s.subs.OnChange, &s.subs.OnRefresh} {
		run := *hook
		*hook = func(ctx context.Context) { run(ctx); applied <- struct{}{} }
	}
	refresh := func() {
		t.Helper()
		file := filepath.Join(s.dir, "subscriptions", subID+".json")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var saved subs.Subscription
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatal(err)
		}
		saved.CheckedAt = time.Now().Add(-1000 * time.Hour)
		if raw, err = json.Marshal(saved); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(ctx)
		ended := make(chan struct{})
		go func() { defer close(ended); s.subs.Run(ctx) }()
		select {
		case <-applied:
		case <-time.After(20 * time.Second):
			t.Error("the subscription wasn't refreshed")
		}
		cancel()
		<-ended
	}

	retries(s, 10*time.Minute)
	before, works := pause(), open()
	// The order says nothing about the servers, and some providers shuffle it.
	body.Store("[" + trojan("b.example.com") + "," + trojan("a.example.com") + "]")
	refresh()
	if !works() {
		t.Fatal("a refresh that changed nothing dropped a connection")
	}
	if got := pause(); before == 0 || got != before {
		t.Fatalf("a refresh that changed nothing moved the pause from %d ticks to %d", before, got)
	}

	body.Store("[" + trojan("c.example.com") + "]")
	refresh()
	if works() {
		t.Fatal("other servers weren't tried at once")
	}
	if got := pause(); got != 0 {
		t.Fatalf("other servers left a pause of %d ticks", got)
	}

	retries(s, 10*time.Minute)
	works = open()
	if _, err := s.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: subID}); err != nil {
		t.Fatal(err)
	}
	if works() || pause() != 0 {
		t.Fatalf("a removal wasn't tried at once: pause of %d ticks", pause())
	}
}

// Nothing runs that a retry could interrupt, and boot depends on it to recover.
func TestRetriesDoNotBackOffWhileNothingRuns(t *testing.T) {
	s := newTestServer(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s.mu.Lock()
	s.state = store.State{Settings: s.state.Settings}
	s.state.Settings.Power = true
	s.state.Settings.ProxyPort = busy.Addr().(*net.TCPAddr).Port
	err = s.reconcileLocked(context.Background())
	s.mu.Unlock()
	if err == nil {
		t.Fatal("setup: a busy port was accepted")
	}
	if got := retries(s, 10*time.Minute); len(got) != 40 {
		t.Fatalf("retried %d times in 10 minutes, want every %s", len(got), retryEvery)
	}
	busy.Close()
	if got := retries(s, retryEvery); len(got) != 1 || !s.xray.Running() {
		t.Fatalf("not running after the port was freed: %q", s.lastErr)
	}
}
