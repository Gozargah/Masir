package subs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// shortLimits shortens the waits of a fetch for one test.
func shortLimits(t *testing.T, whole, direct time.Duration) {
	t.Helper()
	oldWhole, oldDirect := fetchTimeout, directTimeout
	fetchTimeout, directTimeout = whole, direct
	t.Cleanup(func() { fetchTimeout, directTimeout = oldWhole, oldDirect })
}

// site is a provider that answers as it is told to, and counts who asks.
type site struct {
	*httptest.Server
	asked  atomic.Int32
	gone   atomic.Int32 // requests that were given up
	answer atomic.Pointer[func(http.ResponseWriter, *http.Request)]
}

func newSite(t *testing.T, answer func(http.ResponseWriter, *http.Request)) *site {
	t.Helper()
	s := &site{}
	s.answer.Store(&answer)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.asked.Add(1)
		(*s.answer.Load())(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *site) now(answer func(http.ResponseWriter, *http.Request)) { s.answer.Store(&answer) }

func (s *site) silent(_ http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
	s.gone.Add(1)
}

func list(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}

// through makes a proxy that leads every address to s.
func through(s *site) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, s.Listener.Addr().String())
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

// A provider that takes the connection and never answers, directly and through the proxy.
func TestASilentProviderEndsAtTheLimit(t *testing.T) {
	for _, call := range []string{"add", "alter", "refresh", "setup"} {
		t.Run(call, func(t *testing.T) {
			p := newSite(t, list(trojanWS))
			m := newTestManager(t, through(p))
			s, err := m.Add(context.Background(), p.URL+"/old", "mine", 0)
			if err != nil {
				t.Fatal(err)
			}
			p.now(p.silent)
			p.asked.Store(0)
			shortLimits(t, 200*time.Millisecond, 50*time.Millisecond)
			other, ctx := p.URL+"/new", context.Background()
			began := time.Now()
			switch call {
			case "add":
				_, err = m.Add(ctx, other, "", 0)
			case "alter":
				_, err = m.Alter(ctx, s.ID, nil, &other, nil)
			case "refresh":
				_, err = m.Update(ctx, s.ID)
			case "setup":
				_, err = m.Fetch(ctx, other)
			}
			if took := time.Since(began); took < 200*time.Millisecond || took > 2*time.Second {
				t.Errorf("took %s", took)
			}
			if !errors.Is(err, ErrSilent) || !errors.Is(err, ErrFetch) {
				t.Errorf("%v", err)
			}
			if n := p.asked.Load(); n != 2 {
				t.Errorf("the provider was asked %d times, want once each way", n)
			}
			all, _ := m.List()
			if len(all) != 1 || all[0].URL != s.URL || len(all[0].Configs) != 1 || (all[0].LastError != "") != (call == "refresh") {
				t.Errorf("saved: %+v", all)
			}
			eventually(t, "a request was left running", func() bool { return p.gone.Load() == 2 })
		})
	}
}

// Both ways are open at once, and the first list wins: nothing is asked a second time.
func TestDirectAndProxySideBySide(t *testing.T) {
	for _, tc := range []struct {
		name          string
		direct, proxy time.Duration // when each answers
		want          string
		recovered     bool
	}{
		{"the direct one answers late, and first", 150 * time.Millisecond, 5 * time.Second, "trojan", false},
		{"the proxy answers first", 5 * time.Second, 10 * time.Millisecond, "SS", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := func(d time.Duration, body string) func(http.ResponseWriter, *http.Request) {
				return func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-time.After(d):
						_, _ = w.Write([]byte(body))
					case <-r.Context().Done():
					}
				}
			}
			direct, proxied := newSite(t, after(tc.direct, trojanWS)), newSite(t, after(tc.proxy, ssLink()))
			m := newTestManager(t, through(proxied))
			warned := 0
			m.Diagnostic = func(_ context.Context, _, action string, err error) {
				if action == "Direct subscription fetch failed, recovered via proxy" && err != nil {
					warned++
				}
			}
			shortLimits(t, 4*time.Second, 50*time.Millisecond)
			began := time.Now()
			s, err := m.Add(context.Background(), direct.URL, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Configs[0].Protocol == "trojan"; got != (tc.want == "trojan") {
				t.Errorf("servers from the wrong one: %+v", s.Configs[0])
			}
			if took := time.Since(began); took > 2*time.Second {
				t.Errorf("took %s", took)
			}
			if d, p := direct.asked.Load(), proxied.asked.Load(); d != 1 || p != 1 {
				t.Errorf("asked %d times directly and %d through the proxy", d, p)
			}
			if (warned == 1) != tc.recovered {
				t.Errorf("%d diagnostics", warned)
			}
		})
	}
}

// A censoring ISP answers at once, in the provider's place. Its page has no servers.
func TestABlockPageDoesntBeatTheProxy(t *testing.T) {
	isp := newSite(t, list("<html><body>This site is blocked</body></html>"))
	p := newSite(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(ssLink()))
	})
	m := newTestManager(t, through(p))
	began := time.Now()
	s, err := m.Add(context.Background(), isp.URL, "", 0)
	if err != nil || len(s.Configs) != 1 || s.Configs[0].Name != "SS" {
		t.Fatalf("%+v, %v", s, err)
	}
	if isp.asked.Load() != 1 || p.asked.Load() != 1 || time.Since(began) > directTimeout/2 {
		t.Errorf("asked %d and %d times, in %s", isp.asked.Load(), p.asked.Load(), time.Since(began))
	}
}

func TestCancellingEndsTheFetchAndChangesNothing(t *testing.T) {
	for _, call := range []string{"add", "alter", "refresh"} {
		t.Run(call, func(t *testing.T) {
			p := newSite(t, list(trojanWS))
			m := newTestManager(t, through(p))
			s, err := m.Add(context.Background(), p.URL+"/old", "mine", 0)
			if err != nil {
				t.Fatal(err)
			}
			p.now(p.silent)
			p.asked.Store(0)
			shortLimits(t, time.Minute, 20*time.Millisecond)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended, other := make(chan error, 1), p.URL+"/new"
			go func() {
				var err error
				switch call {
				case "add":
					_, err = m.Add(ctx, other, "", 0)
				case "alter":
					_, err = m.Alter(ctx, s.ID, nil, &other, nil)
				case "refresh":
					_, err = m.Update(ctx, s.ID)
				}
				ended <- err
			}()
			eventually(t, "the proxy never joined in", func() bool { return p.asked.Load() == 2 })
			cancel()
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("%v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("it went on")
			}
			eventually(t, "a request was left running", func() bool { return p.gone.Load() == 2 })
			all, _ := m.List()
			if len(all) != 1 || all[0].URL != s.URL || all[0].LastError != "" || !all[0].CheckedAt.Equal(s.CheckedAt) {
				t.Errorf("saved: %+v", all)
			}
		})
	}
}

// What an edit or a refresh saved is applied, however long that takes and whether or not
// the client is still there. Only the answer doesn't wait for it.
func TestTheAnswerDoesntWaitForALongApply(t *testing.T) {
	old := applyWait
	applyWait = 20 * time.Millisecond
	t.Cleanup(func() { applyWait = old })
	p := newSite(t, list(trojanWS))
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.URL+"/old", "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	release, applied := make(chan struct{}), make(chan error, 1)
	m.OnChange = func(ctx context.Context) {
		<-release
		applied <- ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	other := p.URL + "/new"
	for _, call := range []func() (*Subscription, error){
		func() (*Subscription, error) { return m.Alter(ctx, s.ID, nil, &other, nil) },
		func() (*Subscription, error) { return m.Update(ctx, s.ID) },
	} {
		if got, err := call(); err != nil || got.URL != other {
			t.Fatalf("%+v, %v", got, err)
		}
	}
	cancel()
	close(release)
	for range 2 {
		select {
		case err := <-applied:
			if err != nil {
				t.Errorf("applied with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("it was never applied")
		}
	}
}

// The daemon records a panic of the goroutine that answers, and ends. One of its own would
// end it with nothing recorded.
func TestAPanicOfTheApplyIsTheCallers(t *testing.T) {
	p := newSite(t, list(trojanWS))
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.URL+"/sub", "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	m.OnChange = func(context.Context) { panic("boom") }
	defer func() {
		if r := fmt.Sprint(recover()); !strings.HasPrefix(r, "boom\n") {
			t.Errorf("recovered %q", r)
		}
	}()
	_, err = m.Update(context.Background(), s.ID)
	t.Errorf("answered, with %v", err)
}

// After the answer there is no caller left. The panic is recorded once, where the daemon
// decides what comes of it, and doesn't end the process from here.
func TestAPanicAfterTheAnswerIsHandedOver(t *testing.T) {
	old := applyWait
	applyWait = 20 * time.Millisecond
	t.Cleanup(func() { applyWait = old })
	p := newSite(t, list(trojanWS))
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.URL+"/sub", "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	release, got := make(chan struct{}), make(chan string, 2)
	m.OnPanic = func(_ context.Context, where string, value any) {
		got <- fmt.Sprintf("%s: %v\n%s", where, value, debug.Stack())
	}
	m.OnChange = func(context.Context) { <-release; applyThatPanics() }
	if _, err := m.Update(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case r := <-got:
		if !strings.HasPrefix(r, "subscription apply: boom\n") || !strings.Contains(r, "applyThatPanics") {
			t.Errorf("recorded %s", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nobody heard of it")
	}

	applied := 0
	applyWait = 5 * time.Second
	m.OnChange = func(context.Context) { applied++ }
	if _, err := m.Update(context.Background(), s.ID); err != nil || applied != 1 {
		t.Errorf("the next refresh: %v, applied %d times", err, applied)
	}
	if len(got) != 0 {
		t.Errorf("recorded again: %s", <-got)
	}
}

func applyThatPanics() { panic("boom") }

// Nobody waits for a scheduled refresh either.
func TestAPanicOfAScheduledRefreshIsHandedOver(t *testing.T) {
	p := newSite(t, list(trojanWS))
	m := newTestManager(t, nil)
	if _, err := m.Add(context.Background(), p.URL+"/sub", "mine", 0); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return time.Now().Add(1000 * time.Hour) }
	m.OnChange = func(context.Context) { panic("boom") }
	var got []string
	m.OnPanic = func(_ context.Context, where string, value any) { got = append(got, fmt.Sprint(where, ": ", value)) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m.Run(ctx)
	if len(got) != 1 || got[0] != "subscription refresh: boom" {
		t.Errorf("recorded %q", got)
	}
}
