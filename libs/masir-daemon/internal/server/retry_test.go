package server

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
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
