package subs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// provider is a fake subscription server whose body and status can change between fetches.
type provider struct {
	mu     sync.Mutex
	body   string
	status int
	srv    *httptest.Server
}

func newProvider(t *testing.T, body string) *provider {
	p := &provider{body: body, status: http.StatusOK}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		w.Header().Set("Subscription-Userinfo", "upload=1; download=2; total=100; expire=0")
		w.Header().Set("Profile-Update-Interval", "6")
		w.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte("Provider Title")))
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(p.body))
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func balancedProfile(remarks, first, second string) string {
	return `{"remarks":` + strconv.Quote(remarks) + `,"outbounds":[` +
		`{"tag":"proxy-a","protocol":"vless","settings":{"address":` + strconv.Quote(first) + `,"port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls"}},` +
		`{"tag":"proxy-b","protocol":"vless","settings":{"address":` + strconv.Quote(second) + `,"port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls"}}` +
		`],"routing":{"rules":[{"type":"field","network":"tcp,udp","balancerTag":"pool"}],"balancers":[{"tag":"pool","selector":["proxy-"],"strategy":{"type":"leastPing"}}]}}`
}

func (p *provider) set(body string, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.body, p.status = body, status
}

func newTestManager(t *testing.T, proxyDial func(context.Context, string, string) (net.Conn, error)) *Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "subscriptions"), filepath.Join(dir, "active.json"), proxyDial)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAddAndList(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, links())
	m := newTestManager(t, nil)

	s, err := m.Add(ctx, p.srv.URL+"/sub", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Provider Title" || len(s.Configs) != 4 || s.Usage == nil || s.Usage.Total != 100 {
		t.Fatalf("added = %+v", s)
	}
	if s.ProviderIntervalMinutes != 6*60 || m.Interval(s) != DefaultInterval {
		t.Fatalf("interval = %v (provider suggests %dm); the user's setting wins over the provider's", m.Interval(s), s.ProviderIntervalMinutes)
	}
	m.SetInterval(45 * time.Minute)
	if m.Interval(s) != 45*time.Minute {
		t.Fatalf("interval = %v, want the 45m setting", m.Interval(s))
	}
	info, err := os.Stat(m.path(s.ID))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("subscription file: %v, %v", info, err)
	}

	if _, err := m.Add(ctx, p.srv.URL+"/sub", "dup", 0); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate url: got %v", err)
	}
	if _, err := m.Add(ctx, "ftp://x", "", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad url: got %v", err)
	}

	p.set("", http.StatusInternalServerError)
	if _, err := m.Add(ctx, p.srv.URL+"/other", "", 0); !errors.Is(err, ErrFetch) {
		t.Fatalf("failing provider: got %v", err)
	}
	all, err := m.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("a failed add must not be saved; list = %d, %v", len(all), err)
	}
}

// The selection is saved beside the other settings, not in the subscriptions' folder, and
// its copy holds the chosen servers' credentials too.
func TestStartRemovesWhatACrashedSaveOfTheSelectionLeft(t *testing.T) {
	m := newTestManager(t, nil)
	dir := filepath.Dir(m.activePath)
	leftovers := []string{".active.json-0123456789ab", ".active.json-42"}
	keep := []string{
		"active.json",
		"active.json.bad",
		".settings.json-0123456789ab", // another writer's, which may be at work
		".active.json-0123456789abc",
		"subscriptions",
	}
	for _, name := range append(slices.Clone(leftovers), keep...) {
		if name == "subscriptions" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewManager(m.dir, m.activePath, nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(keep)
	if !slices.Equal(got, keep) {
		t.Fatalf("after a start:\n got %q\nwant %q", got, keep)
	}
}

func TestStartRemovesOnlyWhatACrashedSaveLeft(t *testing.T) {
	m := newTestManager(t, nil)
	const id = "0123456789abcdef"
	leftovers := []string{
		"." + id + ".json-0123456789ab", // a pinned write
		"." + id + ".json-4294967295",   // a plain one
		"." + LocalID + ".json-7",
	}
	keep := []string{
		id + ".json",
		LocalID + ".json",
		id + ".json-0123456789ab",          // not hidden
		"." + id + ".json",                 // no suffix
		"." + id + ".json-",                // an empty one
		"." + id + ".json-0123456789abc",   // too long
		"." + id + ".json-ABCDEF012345",    // not ours
		"." + id + ".json-1234567890.json", // something after it
		".0123.json-0123456789ab",          // not a subscription
		".notes.json-0123456789ab",
		"." + id + ".txt-0123456789ab",
		".DS_Store",
	}
	for _, name := range append(slices.Clone(leftovers), keep...) {
		if err := os.WriteFile(filepath.Join(m.dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	folder := "." + id + ".json-99"
	if err := os.Mkdir(filepath.Join(m.dir, folder), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(m.dir, m.activePath, nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := append(slices.Clone(keep), folder)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("after a start:\n got %q\nwant %q", got, want)
	}
}

// Both calls pass the first check, because neither has saved anything while they download.
func TestSameURLTwiceAtOnceIsSavedOnce(t *testing.T) {
	ctx := context.Background()
	for _, alter := range []bool{false, true} {
		t.Run(fmt.Sprintf("alter=%v", alter), func(t *testing.T) {
			var both sync.WaitGroup
			both.Add(2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/same" {
					both.Done()
					both.Wait()
				}
				_, _ = w.Write([]byte(trojanWS))
			}))
			t.Cleanup(srv.Close)
			m := newTestManager(t, nil)
			same, want := srv.URL+"/same", 1
			second := func() error {
				_, err := m.Add(ctx, same, "", 0)
				return err
			}
			if alter {
				other, err := m.Add(ctx, srv.URL+"/other", "", 0)
				if err != nil {
					t.Fatal(err)
				}
				want = 2
				second = func() error {
					_, err := m.Alter(ctx, other.ID, nil, &same, nil)
					return err
				}
			}
			errs := make(chan error, 2)
			go func() { errs <- second() }()
			go func() {
				_, err := m.Add(ctx, same, "", 0)
				errs <- err
			}()
			a, b := <-errs, <-errs
			if a != nil {
				a, b = b, a
			}
			if a != nil || !errors.Is(b, ErrExists) {
				t.Fatalf("results = %v and %v, want one success and one ErrExists", a, b)
			}
			all, err := m.List()
			if err != nil {
				t.Fatal(err)
			}
			// An Alter that lost keeps its own URL; an Add that lost leaves nothing.
			if alter && len(all) == 1 && all[0].URL == same {
				want = 1
			}
			saved := 0
			for _, s := range all {
				if s.URL == same {
					saved++
				}
			}
			if saved != 1 || len(all) != want {
				t.Fatalf("%d of %d subscriptions have the URL, want 1 of %d", saved, len(all), want)
			}
		})
	}
}

func TestListWithErrorsReportsUnreadableSubscription(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	if _, err := m.Add(ctx, p.srv.URL, "mine", 0); err != nil {
		t.Fatal(err)
	}
	bad := "badbadbadbadbad1"
	if err := os.WriteFile(m.path(bad), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	all, failed, err := m.ListWithErrors()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("loadable subscriptions = %d, want 1", len(all))
	}
	if len(failed) != 1 || failed[0] != bad {
		t.Fatalf("failed subscription ids = %v, want [%s]", failed, bad)
	}
}

func TestUpdateKeepsLatencyAndSurvivesFailure(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS+"\n"+ssLink())
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Pretend trojan was tested, then the provider rotates the ss server.
	m.mu.Lock()
	cur, _ := m.load(s.ID)
	for i := range cur.Configs {
		cur.Configs[i].Latency = &Latency{Ms: 42}
	}
	_ = m.save(cur)
	m.mu.Unlock()
	p.set(trojanWS+"\n"+strings.Replace(ssLink(), "8388", "9999", 1), http.StatusOK)

	u, err := m.Update(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := byName(t, u.Configs)
	if got["Trojan WS"].Latency == nil || got["Trojan WS"].Latency.Ms != 42 {
		t.Error("unchanged config lost its latency")
	}
	if got["SS"].Latency != nil || got["SS"].Port != 9999 {
		t.Errorf("changed config = %+v", got["SS"])
	}

	p.set("", http.StatusBadGateway)
	if _, err := m.Update(ctx, s.ID); !errors.Is(err, ErrFetch) {
		t.Fatalf("got %v, want ErrFetch", err)
	}
	after, _ := m.Get(s.ID)
	if after.LastError == "" || len(after.Configs) != 2 || after.UpdatedAt.After(after.CheckedAt) {
		t.Fatalf("after failed update = %+v", after)
	}
}

func TestRefreshApplyOutlivesTheFetch(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(fmt.Sprintf("background=%v", background), func(t *testing.T) {
			p := newProvider(t, trojanWS)
			m := newTestManager(t, nil)
			s, err := m.Add(context.Background(), p.srv.URL, "mine", 0)
			if err != nil {
				t.Fatal(err)
			}
			later := s.CreatedAt.Add(13 * time.Hour)
			m.now = func() time.Time { return later }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var applyCtx context.Context
			m.OnChange = func(ctx context.Context) { applyCtx = ctx }
			if background {
				m.refreshDue(ctx)
			} else if _, err := m.Update(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			if applyCtx == nil {
				t.Fatal("refresh did not apply the saved configs")
			}
			if _, ok := applyCtx.Deadline(); ok {
				t.Fatal("apply inherited the fetch deadline")
			}
			if err := applyCtx.Err(); err != nil {
				t.Fatalf("apply context already canceled: %v", err)
			}
			// A person's Ctrl-C must not stop the apply of servers already saved. The
			// daemon stopping does end a background one.
			cancel()
			if canceled := applyCtx.Err() != nil; canceled != background {
				t.Fatalf("apply canceled with its caller = %v, want %v", canceled, background)
			}
		})
	}
}

func TestCancelledRefreshIsNotAProviderFailure(t *testing.T) {
	var hang atomic.Bool
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(trojanWS))
	}))
	t.Cleanup(srv.Close)
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(m.path(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	hang.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if _, err := m.Update(ctx, s.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("update = %v, want the caller's cancellation", err)
	}
	after, err := os.ReadFile(m.path(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("a cancelled refresh changed the subscription:\n%s", after)
	}
}

func TestScheduledRefreshTellsWhetherServersChanged(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS+"\n"+ssLink())
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	m.OnChange = func(context.Context) { got += "changed" }
	m.OnRefresh = func(context.Context) { got += "refreshed" }
	now := s.CreatedAt
	m.now = func() time.Time { return now }
	twin := strings.Replace(trojanWS, "tr.example.com:443", "twin.example.com:443", 1)
	for _, tc := range []struct{ name, body, want string }{
		{"same", trojanWS + "\n" + ssLink(), "refreshed"},
		{"another order", ssLink() + "\n" + trojanWS, "refreshed"},
		{"new password", ssLink() + "\n" + strings.Replace(trojanWS, "secret", "rotated", 1), "changed"},
		{"new name", ssLink() + "\n" + strings.Replace(strings.Replace(trojanWS, "secret", "rotated", 1), "Trojan%20WS", "Renamed", 1), "changed"},
		{"one less", ssLink(), "changed"},
		{"one more", trojanWS + "\n" + ssLink(), "changed"},
		{"same again", trojanWS + "\n" + ssLink(), "refreshed"},
		// A rule whose saved ID is gone follows the first server with its name.
		{"two with one name", trojanWS + "\n" + ssLink() + "\n" + twin, "changed"},
		{"another name moved between them", trojanWS + "\n" + twin + "\n" + ssLink(), "refreshed"},
		{"the two swapped", twin + "\n" + trojanWS + "\n" + ssLink(), "changed"},
	} {
		p.set(tc.body, http.StatusOK)
		now, got = now.Add(13*time.Hour), ""
		m.refreshDue(ctx)
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// A failed fetch keeps the servers, and says so in LastError.
	p.set("", http.StatusBadGateway)
	now, got = now.Add(13*time.Hour), ""
	if m.refreshDue(ctx); got != "" {
		t.Errorf("failed: %q", got)
	}
}

// lateSubscriptionTransport models work that completes successfully after the
// context expires, as parsing can: cancellation alone does not reject its result.
type lateSubscriptionTransport struct{ body string }

func (tr lateSubscriptionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tr.body)), Header: make(http.Header)}, nil
}

func TestUpdateRejectsSuccessfulResultAfterDeadline(t *testing.T) {
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	previousTimeout := fetchTimeout
	fetchTimeout = 10 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = previousTimeout })
	m.direct = &http.Client{Transport: lateSubscriptionTransport{body: ssLink()}}
	applied := false
	m.OnChange = func(context.Context) { applied = true }
	later := s.CheckedAt.Add(time.Minute)
	m.now = func() time.Time { return later }

	_, err = m.Update(context.Background(), s.ID)
	if !errors.Is(err, ErrFetch) || !errors.Is(err, ErrSilent) {
		t.Fatalf("update = %v, want a fetch timeout", err)
	}
	after, err := m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.LastError, "didn't answer in 30 seconds") || !after.CheckedAt.Equal(later) ||
		!after.UpdatedAt.Equal(s.UpdatedAt) || len(after.Configs) != 1 || after.Configs[0].ID != s.Configs[0].ID {
		t.Fatalf("late result did not preserve the subscription: %+v", after)
	}
	if applied {
		t.Fatal("late result was applied")
	}
}

type directFailureTransport struct{}

func (directFailureTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("direct fetch failed")
}

// A diagnostic write after a successful proxied fetch must not make the fetch
// look late just because the write ran past the fetch budget.
func TestDiagnosticDelayDoesNotRejectInBudgetProxyFetch(t *testing.T) {
	p := newProvider(t, trojanWS)
	m := newTestManager(t, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, p.srv.Listener.Addr().String())
	})
	m.direct = &http.Client{Transport: directFailureTransport{}}
	s, err := m.Add(context.Background(), "http://sub.invalid/x", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	previousTimeout := fetchTimeout
	fetchTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = previousTimeout })
	diagnostics := 0
	m.Diagnostic = func(_ context.Context, level, action string, _ error) {
		if level != "warn" || action != "Direct subscription fetch failed, recovered via proxy" {
			t.Errorf("diagnostic = %s %q", level, action)
		}
		diagnostics++
		time.Sleep(450 * time.Millisecond)
	}
	p.set(strings.Replace(trojanWS, "one.example.com", "two.example.com", 1), http.StatusOK)
	later := s.CheckedAt.Add(time.Minute)
	m.now = func() time.Time { return later }
	updated, err := m.Update(context.Background(), s.ID)
	if err != nil {
		t.Fatalf("update = %v, want success despite diagnostic delay", err)
	}
	if updated.LastError != "" || !updated.CheckedAt.Equal(later) {
		t.Fatalf("updated = %+v", updated)
	}
	if diagnostics != 1 {
		t.Fatalf("diagnostic calls = %d, want 1", diagnostics)
	}
}

func TestUpdateTimeoutKeepsExistingConfigs(t *testing.T) {
	previousTimeout := fetchTimeout
	fetchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = previousTimeout })

	for _, viaProxy := range []bool{false, true} {
		t.Run(fmt.Sprintf("viaProxy=%v", viaProxy), func(t *testing.T) {
			var hang atomic.Bool
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hang.Load() {
					if viaProxy {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					<-r.Context().Done()
					return
				}
				_, _ = w.Write([]byte(trojanWS))
			}))
			t.Cleanup(provider.Close)
			m := newTestManager(t, nil)
			s, err := m.Add(context.Background(), provider.URL, "mine", 0)
			if err != nil {
				t.Fatal(err)
			}
			var proxied atomic.Bool
			if viaProxy {
				proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					proxied.Store(true)
					<-r.Context().Done()
				}))
				t.Cleanup(proxy.Close)
				m.viaProxy = &http.Client{Transport: &http.Transport{
					DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, network, proxy.Listener.Addr().String())
					},
				}}
			}
			hang.Store(true)
			// The caller allows much longer; Update must enforce its own deadline.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = m.Update(ctx, s.ID)
			// What the provider did say, one way, is worth more than that it was silent the other.
			if !errors.Is(err, ErrFetch) || errors.Is(err, ErrSilent) == viaProxy ||
				(viaProxy && !strings.Contains(err.Error(), "provider returned 502 Bad Gateway; via proxy: no answer in time")) {
				t.Fatalf("update = %v, want a fetch timeout", err)
			}
			if ctx.Err() != nil {
				t.Fatal("update waited for the caller's deadline")
			}
			if viaProxy && !proxied.Load() {
				t.Fatal("refresh did not retry through the proxy")
			}
			after, err := m.Get(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.LastError == "" || !after.CheckedAt.After(s.CheckedAt) || !after.UpdatedAt.Equal(s.UpdatedAt) ||
				len(after.Configs) != 1 || after.Configs[0].ID != s.Configs[0].ID {
				t.Fatalf("timeout did not preserve the subscription: %+v", after)
			}
		})
	}
}

func TestFetchRetriesThroughProxy(t *testing.T) {
	p := newProvider(t, trojanWS)
	var proxied bool
	m := newTestManager(t, func(ctx context.Context, network, _ string) (net.Conn, error) {
		proxied = true
		return (&net.Dialer{}).DialContext(ctx, network, p.srv.Listener.Addr().String())
	})
	// .invalid never resolves, so only the proxy path can reach the provider.
	s, err := m.Add(context.Background(), "http://sub.invalid/x", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !proxied || len(s.Configs) != 1 {
		t.Fatalf("proxied=%v configs=%d", proxied, len(s.Configs))
	}
}

// A blocked provider often accepts the connection, or drops it, and never answers.
func TestUpdateFallsBackToTheProxyWhenTheDirectRouteHangs(t *testing.T) {
	previousTimeout, previousDirect := fetchTimeout, directTimeout
	fetchTimeout, directTimeout = 3*time.Second, 50*time.Millisecond
	t.Cleanup(func() { fetchTimeout, directTimeout = previousTimeout, previousDirect })

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	p := newProvider(t, trojanWS)
	var dials atomic.Int32
	m := newTestManager(t, func(ctx context.Context, network, _ string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, p.srv.Listener.Addr().String())
	})
	s, err := m.Add(context.Background(), "http://"+silent.Addr().String()+"/sub", "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	dials.Store(0)
	m.viaProxy.CloseIdleConnections()
	p.set(ssLink(), http.StatusOK)
	u, err := m.Update(context.Background(), s.ID)
	if err != nil {
		t.Fatalf("update = %v, want success through the proxy", err)
	}
	if len(u.Configs) != 1 || u.Configs[0].Name != "SS" || dials.Load() != 1 {
		t.Fatalf("configs = %+v after %d proxy dials, want the new server after 1", u.Configs, dials.Load())
	}
}

// With masir off nothing can take over, so a slow provider keeps the time it always had.
func TestSlowProviderIsNotCutShortWithoutAProxy(t *testing.T) {
	previousDirect := directTimeout
	directTimeout = 50 * time.Millisecond
	t.Cleanup(func() { directTimeout = previousDirect })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(4 * directTimeout)
		_, _ = w.Write([]byte(trojanWS))
	}))
	t.Cleanup(slow.Close)
	m := newTestManager(t, func(context.Context, string, string) (net.Conn, error) { return nil, xray.ErrNotRunning })
	if _, err := m.Add(context.Background(), slow.URL, "", 0); err != nil {
		t.Fatalf("a slow provider failed: %v", err)
	}
}

// A subscription whose servers have all expired is the one that most needs its refresh,
// and then the proxy runs but reaches nothing.
func TestSlowProviderIsWaitedForWhenTheProxyFails(t *testing.T) {
	previousDirect := directTimeout
	directTimeout = 50 * time.Millisecond
	t.Cleanup(func() { directTimeout = previousDirect })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(4 * directTimeout)
		_, _ = w.Write([]byte(trojanWS))
	}))
	t.Cleanup(slow.Close)
	m := newTestManager(t, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("the proxy's server doesn't answer")
	})
	if _, err := m.Add(context.Background(), slow.URL, "", 0); err != nil {
		t.Fatalf("a slow provider failed behind a dead proxy: %v", err)
	}
}

func TestAlterAndRemove(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, _ := m.Add(ctx, p.srv.URL, "old", 0)

	name, interval := "new", uint32(90)
	a, err := m.Alter(ctx, s.ID, &name, nil, &interval)
	if err != nil || a.Name != "new" || m.Interval(a) != 90*time.Minute {
		t.Fatalf("alter = %+v, %v", a, err)
	}
	empty := " "
	if _, err := m.Alter(ctx, s.ID, &empty, nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name: got %v", err)
	}
	bad := "http://sub.invalid/x"
	if _, err := m.Alter(ctx, s.ID, nil, &bad, nil); !errors.Is(err, ErrFetch) {
		t.Fatalf("unreachable url: got %v", err)
	}
	if g, _ := m.Get(s.ID); g.URL != s.URL {
		t.Fatal("a url that failed to fetch was saved")
	}

	sel := Active{SubscriptionID: s.ID, ConfigID: s.Configs[0].ID, Name: s.Configs[0].Name, Outbound: s.Configs[0].Outbound}
	if err := m.SetActive(sel); err != nil {
		t.Fatal(err)
	}
	changes := 0
	m.OnChange = func(context.Context) { changes++ }
	if err := m.Remove(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after remove: %v", err)
	}
	if a, _ := m.Active(); a.ConfigID != sel.ConfigID || !sameJSON(a.Outbound, sel.Outbound) {
		t.Fatalf("the selection should keep running from its copy, got %+v", a)
	}
	if changes != 1 {
		t.Fatalf("OnChange called %d times, want 1", changes)
	}
	if err := m.Remove(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestIDsCantEscapeDir(t *testing.T) {
	m := newTestManager(t, nil)
	for _, id := range []string{"../active", "../../etc/passwd", "", "ABCDEF0123456789"} {
		if _, err := m.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound", id, err)
		}
	}
}

func TestFollowActive(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS+"\n"+ssLink())
	m := newTestManager(t, nil)
	changes := 0
	m.OnChange = func(context.Context) { changes++ }
	s, _ := m.Add(ctx, p.srv.URL, "", 0)
	tr := byName(t, s.Configs)["Trojan WS"]
	_ = m.SetActive(Active{SubscriptionID: s.ID, ConfigID: tr.ID, Name: tr.Name, Outbound: tr.Outbound})

	// Same settings: the selection stays.
	if _, err := m.Update(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if a, _ := m.Active(); a.ConfigID != tr.ID || changes != 1 {
		t.Fatalf("active=%+v changes=%d", a, changes)
	}

	// Credentials rotated, same name: follow it, copy included.
	p.set(strings.Replace(trojanWS, "secret", "rotated", 1)+"\n"+ssLink(), http.StatusOK)
	u, _ := m.Update(ctx, s.ID)
	rotated := byName(t, u.Configs)["Trojan WS"]
	a, _ := m.Active()
	if a.ConfigID != rotated.ID || !sameJSON(a.Outbound, rotated.Outbound) {
		t.Fatalf("active=%+v, want the rotated config", a)
	}
	if c, ok := m.Find(s.ID, tr.ID, tr.Name); !ok || c.ID != rotated.ID {
		t.Fatalf("Find by the old ID and name = %v, %v", c.ID, ok)
	}

	// Gone entirely: the copy keeps running.
	p.set(ssLink(), http.StatusOK)
	_, _ = m.Update(ctx, s.ID)
	if b, _ := m.Active(); b.ConfigID != a.ConfigID || !sameJSON(b.Outbound, a.Outbound) {
		t.Fatalf("active=%+v, want it unchanged", b)
	}
	if _, ok := m.Find(s.ID, tr.ID, tr.Name); ok {
		t.Fatal("Find should fail once the config is gone")
	}
}

func TestDue(t *testing.T) {
	now := time.Now()
	s := Subscription{CreatedAt: now.Add(-time.Hour), CheckedAt: now.Add(-time.Hour)}
	if s.due(now, DefaultInterval, time.Time{}) {
		t.Error("due an hour into a 12h interval")
	}
	if !s.due(now, 30*time.Minute, time.Time{}) {
		t.Error("not due an hour into a 30m setting")
	}
	s.CustomIntervalMinutes = 30
	if !s.due(now, DefaultInterval, time.Time{}) {
		t.Error("its own 30m interval wins over the setting")
	}
	s = Subscription{CheckedAt: now.Add(-45 * time.Minute), LastError: "boom"}
	if !s.due(now, DefaultInterval, time.Time{}) {
		t.Error("a failed subscription should retry before its next interval")
	}
	if s.due(now, DefaultInterval, now.Add(time.Second)) {
		t.Error("due before the retry its failures earned")
	}
}

func TestFailedRefreshRetriesSoonThenBacksOff(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := s.CreatedAt.Add(DefaultInterval)
	m.now = func() time.Time { return now }
	// refresh runs what Run would, and reports whether the subscription was tried.
	refresh := func() bool {
		t.Helper()
		m.refreshDue(ctx)
		got, err := m.Get(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.CheckedAt.Equal(now)
	}
	failInARow := func() {
		t.Helper()
		p.set("", http.StatusBadGateway)
		if !refresh() {
			t.Fatal("not refreshed when its interval was over")
		}
		for i, minutes := range []int{1, 5, 15, 30, 30} {
			delay := time.Duration(minutes) * time.Minute
			failedAt := now
			if wait := m.nextCheck(); wait < min(delay, checkEvery) || wait > checkEvery || (minutes == 1 && wait > 2*delay) {
				t.Fatalf("after failure %d Run sleeps %v", i+1, wait)
			}
			if now = failedAt.Add(delay - time.Second); refresh() {
				t.Fatalf("failure %d was retried before %v", i+1, delay)
			}
			if now = failedAt.Add(delay + delay/10); !refresh() {
				t.Fatalf("failure %d was not retried after %v", i+1, delay)
			}
		}
	}
	failInARow()
	p.set(trojanWS, http.StatusOK)
	now = now.Add(time.Hour)
	if !refresh() || m.nextCheck() != checkEvery {
		t.Fatalf("after a success Run sleeps %v, want the regular %v", m.nextCheck(), checkEvery)
	}
	now = now.Add(DefaultInterval)
	failInARow()
}

func TestRunRetriesWithoutWaitingForTheRegularCheck(t *testing.T) {
	previousDelays := retryDelays
	retryDelays = []time.Duration{300 * time.Millisecond} // longer than a slow disk takes to save
	t.Cleanup(func() { retryDelays = previousDelays })
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	p.set("", http.StatusBadGateway)
	if _, err := m.Update(context.Background(), s.ID); !errors.Is(err, ErrFetch) {
		t.Fatalf("got %v, want ErrFetch", err)
	}
	refreshed := make(chan struct{}, 1)
	m.OnChange = func(context.Context) { refreshed <- struct{}{} }
	tries := 0
	m.Diagnostic = func(context.Context, string, string, error) {
		if tries++; tries == 3 {
			p.set(trojanWS, http.StatusOK)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	select {
	case <-refreshed:
	case <-time.After(10 * time.Second):
		t.Error("Run did not retry")
	}
	cancel()
	<-done
}

// A refresh the person asked for can fail while Run is asleep until the regular check. Its
// retry is due sooner than that.
func TestRunRetriesAFailureThatCameWhileItSlept(t *testing.T) {
	previousDelays := retryDelays
	retryDelays = []time.Duration{300 * time.Millisecond}
	t.Cleanup(func() { retryDelays = previousDelays })
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	time.Sleep(200 * time.Millisecond) // nothing is due, so Run is asleep by now
	p.set("", http.StatusBadGateway)
	if _, err := m.Update(context.Background(), s.ID); !errors.Is(err, ErrFetch) {
		t.Fatalf("got %v, want ErrFetch", err)
	}
	refreshed := make(chan struct{}, 1)
	m.OnChange = func(context.Context) { refreshed <- struct{}{} }
	p.set(trojanWS, http.StatusOK)
	select {
	case <-refreshed:
	case <-time.After(10 * time.Second):
		t.Error("Run slept through the retry")
	}
	cancel()
	<-done
}

// A failure that was saved before this process started has no count here, and is retried
// a minute after it happened. Run must not sleep past that.
func TestRunWakesForAFailureFromBeforeItStarted(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, trojanWS)
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	p.set("", http.StatusBadGateway)
	if _, err := m.Update(ctx, s.ID); !errors.Is(err, ErrFetch) {
		t.Fatalf("got %v, want ErrFetch", err)
	}
	failed, err := m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := failed.CheckedAt.Add(10 * time.Second)
	next.now = func() time.Time { return now }
	if wait := next.nextCheck(); wait != 50*time.Second {
		t.Fatalf("Run sleeps %v, want the 50s left until the retry", wait)
	}
	now = failed.CheckedAt.Add(2 * time.Minute)
	if wait := next.nextCheck(); wait != checkEvery {
		t.Fatalf("Run sleeps %v after the retry was due, want the regular %v", wait, checkEvery)
	}
}

func TestTestLatency(t *testing.T) {
	ctx := context.Background()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	p := newProvider(t, `[{"tag":"works","protocol":"freedom"},{"tag":"dead","protocol":"blackhole"}]`)
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "", 0)
	if err != nil {
		t.Fatal(err)
	}

	reader, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Latency{}
	if err := m.TestLatency(ctx, s.ID, nil, target.URL, nil, func(id string, l Latency) {
		got[id] = l
		c, err := reader.Config(s.ID, id)
		if err != nil || c.Latency == nil || c.Latency.Ms != l.Ms || c.Latency.Error != l.Error || !c.Latency.TestedAt.Equal(l.TestedAt) {
			t.Errorf("probe %s reported before its result was saved (read error: %v)", id, err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	cfg := byName(t, s.Configs)
	if l := got[cfg["works"].ID]; l.Error != "" {
		t.Errorf("freedom probe failed: %+v", l)
	}
	if l := got[cfg["dead"].ID]; l.Error == "" {
		t.Errorf("blackhole probe succeeded: %+v", l)
	}

	saved, _ := m.Get(s.ID)
	for _, c := range saved.Configs {
		if c.Latency == nil || c.Latency.TestedAt.IsZero() {
			t.Errorf("%s: latency not saved", c.Name)
		}
	}

	if err := m.TestLatency(ctx, s.ID, []string{"nope"}, target.URL, nil, func(string, Latency) {}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown config id: %v", err)
	}
}

// instantResults is a manager with n servers whose tests end at once, without a probe:
// each calls build, which must fail.
func instantResults(t *testing.T, n int, build func(i int) error) (*Manager, *Subscription) {
	t.Helper()
	m := newTestManager(t, nil)
	s := &Subscription{ID: newID(), Name: "many"}
	for i := range n {
		out := json.RawMessage(fmt.Sprintf(`{"protocol":"freedom","tag":"%d"}`, i))
		s.Configs = append(s.Configs, Config{ID: fmt.Sprintf("c%d", i), Outbound: out, Profile: &OutboundProfile{Outbounds: []json.RawMessage{out}}})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.save(s); err != nil {
		t.Fatal(err)
	}
	m.BuildProbeProfile = func(c Config) ([]byte, error) {
		i, _ := strconv.Atoi(strings.TrimPrefix(c.ID, "c"))
		return nil, build(i)
	}
	return m, s
}

// A refresh can drop a server between a client's list and its request. The others are still
// tested; only a request with nothing left to test is refused.
func TestLatencySkipsServersThatLeft(t *testing.T) {
	m, s := instantResults(t, 3, func(int) error { return errors.New("no probe") })
	var got []string
	report := func(id string, _ Latency) { got = append(got, id) }
	if err := m.TestLatency(t.Context(), s.ID, []string{"c0", "gone", "c2"}, "", nil, report); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"c0", "c2"}) {
		t.Fatalf("tested %v", got)
	}
	got = nil
	if err := m.TestLatency(t.Context(), s.ID, []string{"gone", "gone too"}, "", nil, report); !errors.Is(err, ErrNotFound) || len(got) != 0 {
		t.Fatalf("nothing left to test: %v, tested %v", err, got)
	}
}

func TestLatencyResultsShareWrites(t *testing.T) {
	const n = 500
	m, s := instantResults(t, n, func(int) error { return errors.New("no route") })
	reader, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Every write replaces the file, and at least one report follows each.
	writes, reports := 0, 0
	var last os.FileInfo
	err = m.TestLatency(context.Background(), s.ID, nil, "", nil, func(id string, l Latency) {
		reports++
		fi, err := os.Stat(m.path(s.ID))
		if err != nil {
			t.Error(err)
			return
		}
		if !sameFileStat(last, fi) {
			writes++
			last = fi
		}
		c, err := reader.Config(s.ID, id)
		if err != nil || c.Latency == nil || c.Latency.Error != l.Error || !c.Latency.TestedAt.Equal(l.TestedAt) {
			t.Errorf("%s reported before its result was saved (read error: %v)", id, err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if reports != n || writes > n/5 {
		t.Fatalf("%d reports after %d writes, want %d reports and far fewer writes", reports, writes, n)
	}
}

func TestCancelledLatencyTestKeepsFinishedResults(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const finished = 100
	m, s := instantResults(t, 2*finished, func(i int) error {
		if i == finished {
			cancel()
		}
		return errors.New("no route")
	})
	reported := map[string]bool{}
	if err := m.TestLatency(ctx, s.ID, nil, "", nil, func(id string, _ Latency) { reported[id] = true }); err != nil {
		t.Fatal(err)
	}
	after, err := m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range after.Configs {
		if want := i < finished; reported[c.ID] != want || (c.Latency != nil) != want {
			t.Fatalf("%s: reported=%v saved=%v, want %v", c.ID, reported[c.ID], c.Latency != nil, want)
		}
	}
}

// sameJSON compares by content: saved files are indented, freshly parsed configs aren't.
func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	return json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil && bytes.Equal(ca.Bytes(), cb.Bytes())
}

// A balanced profile's member addresses changing must not change the profile's
// identity: favourites, active selection, rules and history refer to it by ID.
func TestUpdatePreservesConfigIDWhenProfileRotates(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t, balancedProfile("Pool", "a.example.com", "b.example.com"))
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	old := s.Configs[0]
	if err := m.SetActive(old.Active(s.ID)); err != nil {
		t.Fatal(err)
	}

	p.set(balancedProfile("Pool", "a-new.example.com", "b-new.example.com"), http.StatusOK)
	u, err := m.Update(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := u.Configs[0]
	if got.ID != old.ID {
		t.Fatalf("profile ID changed from %q to %q when its members rotated", old.ID, got.ID)
	}
	if got.ContentID() == old.ContentID() {
		t.Fatal("rotated profile kept its old content fingerprint")
	}
	if got.Profile == nil || !bytes.Contains(got.Profile.Outbounds[1], []byte("b-new.example.com")) {
		t.Fatalf("profile content did not update: %+v", got.Profile)
	}
	if c, ok := m.Find(s.ID, old.ID, ""); !ok || c.ID != old.ID || !bytes.Contains(c.Profile.Outbounds[1], []byte("b-new.example.com")) {
		t.Fatalf("Find by the old ID did not follow the rotated profile: %+v, %v", c, ok)
	}
	a, err := m.Active()
	if err != nil {
		t.Fatal(err)
	}
	if a.ConfigID != old.ID || a.Profile == nil || !bytes.Contains(a.Profile.Outbounds[1], []byte("b-new.example.com")) {
		t.Fatalf("active selection kept stale profile content: %+v", a)
	}
}

// Duplicate remarks keep each entry's occurrence slot when every balanced profile's
// members change together.
func TestUpdatePreservesDuplicateNameSlotsInOrder(t *testing.T) {
	ctx := context.Background()
	body := func(first, second string) string {
		return "[" + balancedProfile("Pool", first+"-a.example.com", first+"-b.example.com") + "," +
			balancedProfile("Pool", second+"-a.example.com", second+"-b.example.com") + "]"
	}
	p := newProvider(t, body("one", "two"))
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Configs) != 2 {
		t.Fatalf("configs = %d, want 2", len(s.Configs))
	}
	oldIDs := []string{s.Configs[0].ID, s.Configs[1].ID}

	p.set(body("one-new", "two-new"), http.StatusOK)
	u, err := m.Update(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Configs) != 2 {
		t.Fatalf("configs = %d, want 2", len(u.Configs))
	}
	for i, want := range oldIDs {
		if u.Configs[i].ID != want {
			t.Errorf("config %d ID = %q, want %q", i, u.Configs[i].ID, want)
		}
	}
	if !bytes.Contains(u.Configs[1].Profile.Outbounds[1], []byte("two-new-b.example.com")) {
		t.Fatalf("second profile did not rotate: %+v", u.Configs[1].Profile)
	}
}

func TestReconcileConfigIDsFollowsContentOverRemarkSwap(t *testing.T) {
	x := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"x.example.com","port":443}]}}`)
	y := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"y.example.com","port":443}]}}`)
	xID, yID := configID(x), configID(y)
	old := []Config{
		{ID: xID, Name: "A", Address: "x.example.com", Port: 443, Outbound: x},
		{ID: yID, Name: "B", Address: "y.example.com", Port: 443, Outbound: y},
	}
	next := []Config{
		{ID: yID, Name: "A", Address: "y.example.com", Port: 443, Outbound: y},
		{ID: xID, Name: "B", Address: "x.example.com", Port: 443, Outbound: x},
	}
	got := reconcileConfigIDs(old, next)
	if got[0].ID != yID || got[1].ID != xID {
		t.Fatalf("swapped remarks changed content identities: got [%q %q], want [%q %q]", got[0].ID, got[1].ID, yID, xID)
	}
}

func TestReconcileConfigIDsReservesPreviousIDs(t *testing.T) {
	x := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"x.example.com","port":443}]}}`)
	y := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"y.example.com","port":443}]}}`)
	old := []Config{
		// Rotated from content x to y while keeping the ID originally derived from x.
		{ID: configID(x), Name: "A", Address: "y.example.com", Port: 443, Outbound: y},
	}
	next := []Config{
		// New entry whose fresh content hash would equal the removed entry's stale ID.
		{ID: configID(x), Name: "C", Address: "x.example.com", Port: 443, Outbound: x},
	}
	got := reconcileConfigIDs(old, next)
	if got[0].ID == old[0].ID || got[0].ID == "" {
		t.Fatalf("new config inherited a reserved old ID: %q", got[0].ID)
	}
}

func TestReconcileConfigIDsDoesNotPairDuplicateNamesWhenCountChanges(t *testing.T) {
	outbound := func(address string) json.RawMessage {
		return json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"` + address + `.example.com","port":443}]}}`)
	}
	first, second := outbound("first"), outbound("second")
	survivor := outbound("survivor")
	old := []Config{
		{ID: "aaaaaaaaaaaa", Name: "Pool", Address: "first.example.com", Port: 443, Outbound: first},
		{ID: "bbbbbbbbbbbb", Name: "Pool", Address: "second.example.com", Port: 443, Outbound: second},
	}
	nextID := configID(survivor)
	next := []Config{
		{ID: nextID, Name: "Pool", Address: "survivor.example.com", Port: 443, Outbound: survivor},
	}
	got := reconcileConfigIDs(old, next)
	if got[0].ID != nextID {
		t.Fatalf("survivor ID = %q, want new content ID %q (neither removed entry's ID)", got[0].ID, nextID)
	}
	if got[0].ID == "aaaaaaaaaaaa" || got[0].ID == "bbbbbbbbbbbb" {
		t.Fatalf("removed duplicate entry's ID moved to the survivor: %q", got[0].ID)
	}
}

func TestBackgroundRefreshIsParallelWithATimeoutEach(t *testing.T) {
	ctx := context.Background()
	m := newTestManager(t, nil)

	// One healthy provider and three that hang once added.
	good := newProvider(t, links())
	var hang atomic.Bool
	var active, peak atomic.Int32
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(links()))
	}))
	t.Cleanup(stuck.Close)

	goodSub, err := m.Add(ctx, good.srv.URL+"/sub", "good", 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := m.Add(ctx, fmt.Sprintf("%s/sub%d", stuck.URL, i), fmt.Sprintf("stuck%d", i), 0); err != nil {
			t.Fatal(err)
		}
	}
	hang.Store(true)

	previousTimeout := fetchTimeout
	fetchTimeout = 2 * time.Second
	t.Cleanup(func() { fetchTimeout = previousTimeout })
	later := time.Now().Add(13 * time.Hour) // everything is due
	m.now = func() time.Time { return later }

	m.refreshDue(ctx)
	// Assert request overlap directly. Disk writes and GC after requests finish
	// can exceed a wall-clock threshold on shared CI runners.
	if got := peak.Load(); got != 3 {
		t.Fatalf("peak concurrent refreshes = %d, want 3", got)
	}
	all, _ := m.List()
	for _, s := range all {
		switch {
		case s.ID == goodSub.ID && (s.LastError != "" || !s.CheckedAt.Equal(later)):
			t.Errorf("the healthy subscription should refresh despite the stuck ones: %+v", s)
		case s.ID != goodSub.ID && s.LastError == "":
			t.Errorf("%s hung and should have timed out with an error", s.Name)
		}
	}
}

func TestFollowActiveDuplicateNames(t *testing.T) {
	ctx := context.Background()
	second := strings.ReplaceAll(strings.Replace(trojanWS, "Trojan%20WS", "آلمان", 1), "tr.example.com", "second.example.com")
	third := strings.ReplaceAll(second, "second.example.com", "third.example.com")
	p := newProvider(t, ssLink()+"\n"+second+"\n"+third)
	m := newTestManager(t, nil)
	s, err := m.Add(ctx, p.srv.URL, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetActive(s.Configs[2].Active(s.ID)); err != nil {
		t.Fatal(err)
	}
	p.set(strings.ReplaceAll(ssLink()+"\n"+second+"\n"+third, "secret", "rotated"), http.StatusOK)
	updated, err := m.Update(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	active, err := m.Active()
	if err != nil {
		t.Fatal(err)
	}
	if active.ConfigID != updated.Configs[2].ID {
		t.Fatal("refresh switched from the selected third server to the other server named آلمان")
	}
	p.set(strings.ReplaceAll(ssLink()+"\n"+third+"\n"+second, "secret", "rotated-again"), http.StatusOK)
	updated, err = m.Update(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	active, err = m.Active()
	if err != nil {
		t.Fatal(err)
	}
	if active.ConfigID != updated.Configs[1].ID {
		t.Fatal("reordering duplicate names changed the selected server")
	}
}

func TestActiveReplacementAmbiguousNames(t *testing.T) {
	old := Config{ID: "old", Name: "آلمان", Outbound: json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"gone.example.com","port":443}]}}`)}
	configs := []Config{
		{ID: "second", Name: "آلمان", Address: "second.example.com", Port: 443},
		{ID: "third", Name: "آلمان", Address: "third.example.com", Port: 443},
	}
	if _, ok := activeReplacement(old.Active("sub"), configs); ok {
		t.Fatal("ambiguous names must keep the saved selection")
	}
}

func TestFollowActiveTransportIdentity(t *testing.T) {
	for _, tc := range []struct{ name, selected, other, updated string }{
		{"ws path", strings.Replace(trojanWS, "%2Fws", "%2Fchosen", 1), trojanWS, ""},
		{"ws host", strings.Replace(trojanWS, "path=%2Fws", "path=%2Fws&host=chosen.example.com", 1), strings.Replace(trojanWS, "path=%2Fws", "path=%2Fws&host=other.example.com", 1), ""},
		{"tcp raw alias", strings.Replace(vlessReality, "DE%20Reality", "same", 1), strings.ReplaceAll(strings.Replace(vlessReality, "DE%20Reality", "same", 1), "de.example.com", "other.example.com"), "raw"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			p := newProvider(t, tc.other+"\n"+tc.selected)
			m := newTestManager(t, nil)
			s, err := m.Add(ctx, p.srv.URL, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.SetActive(s.Configs[1].Active(s.ID)); err != nil {
				t.Fatal(err)
			}
			rotated := strings.ReplaceAll(strings.ReplaceAll(tc.selected, "secret", "rotated"), "b831381d", "a831381d")
			if tc.updated != "" {
				var docs []map[string]json.RawMessage
				for _, c := range s.Configs {
					var doc map[string]json.RawMessage
					if err := json.Unmarshal(c.Outbound, &doc); err != nil {
						t.Fatal(err)
					}
					doc["tag"], _ = json.Marshal(c.Name)
					docs = append(docs, doc)
				}
				raw, err := json.Marshal(docs)
				if err != nil {
					t.Fatal(err)
				}
				body := strings.ReplaceAll(string(raw), "b831381d", "a831381d")
				body = strings.ReplaceAll(body, `"network":"tcp"`, `"network":"raw"`)
				p.set(body, http.StatusOK)
			}
			if tc.updated == "" {
				p.set(tc.other+"\n"+rotated, http.StatusOK)
			}
			u, err := m.Update(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			a, err := m.Active()
			if err != nil {
				t.Fatal(err)
			}
			if a.ConfigID != u.Configs[1].ID {
				t.Fatal("did not follow the selected endpoint after credential rotation")
			}
		})
	}
}

func TestActiveReplacementWebSocketDefaults(t *testing.T) {
	makeConfig := func(id, path, host, sni string) Config {
		raw := fmt.Sprintf(`{"protocol":"trojan","settings":{"servers":[{"address":"server.example.com","port":443,"password":%q}]},"streamSettings":{"network":"ws","security":"tls","tlsSettings":{"serverName":%q},"wsSettings":{"path":%q,"host":%q}}}`, id, sni, path, host)
		return Config{ID: id, Name: "آلمان", Address: "server.example.com", Port: 443, Outbound: json.RawMessage(raw)}
	}
	for _, tc := range []struct{ name, oldPath, newPath, oldHost, newHost, sni string }{
		{"TLS host fallback", "/ws", "/ws", "", "a.example.com", "a.example.com"},
		{"destination host fallback", "/ws", "/ws", "", "server.example.com", ""},
		{"explicit host precedence", "/ws", "/ws", "a.example.com", "a.example.com", "different.example.com"},
		{"relative path", "/ws", "ws", "a.example.com", "a.example.com", ""},
		{"empty path", "", "/", "a.example.com", "a.example.com", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := makeConfig("old", tc.oldPath, tc.oldHost, tc.sni)
			want := makeConfig("rotated", tc.newPath, tc.newHost, tc.sni)
			other := makeConfig("other", "/ws", "", "b.example.com")
			if tc.name == "TLS host fallback" {
				t.Run("uppercase TLS", func(t *testing.T) {
					upper := func(c Config) Config {
						c.Outbound = bytes.ReplaceAll(c.Outbound, []byte(`"security":"tls"`), []byte(`"security":"TLS"`))
						return c
					}
					wrong := makeConfig("wrong", "/ws", "server.example.com", tc.sni)
					got, ok := activeReplacement(upper(old).Active("sub"), []Config{upper(wrong), upper(want)})
					if !ok || got.ID != want.ID {
						t.Fatalf("uppercase TLS replacement = %q, %v", got.ID, ok)
					}
					got, ok = activeReplacement(upper(old).Active("sub"), []Config{wrong, want})
					if !ok || got.ID != want.ID {
						t.Fatalf("mixed-case TLS replacement = %q, %v", got.ID, ok)
					}
				})
			}
			got, ok := activeReplacement(old.Active("sub"), []Config{other, want})
			if !ok || got.ID != want.ID {
				t.Fatalf("replacement = %q, %v; want rotated", got.ID, ok)
			}
		})
	}
}

func TestSharedSourceIsStoredOnce(t *testing.T) {
	var outbounds []json.RawMessage
	for i := range 1000 {
		outbounds = append(outbounds, json.RawMessage(fmt.Sprintf(`{"tag":"node-%d","protocol":"vless","settings":{"address":"node-%d.example.com","port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls"}}`, i, i)))
	}
	source, err := json.Marshal(map[string]any{"notes": strings.Repeat("x", 1<<20), "outbounds": outbounds})
	if err != nil {
		t.Fatal(err)
	}
	configs, err := Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1000 {
		t.Fatalf("configs: %d", len(configs))
	}
	m, err := NewManager(filepath.Join(t.TempDir(), "subscriptions"), filepath.Join(t.TempDir(), "active.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	sub := &Subscription{ID: "0123456789abcdef", Configs: configs}
	if err := m.save(sub); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.path(sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 3*len(source) {
		t.Fatalf("duplicated source storage: input=%d saved=%d", len(source), len(data))
	}
	loaded, err := m.Get(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Sources) != 1 {
		t.Fatalf("stored sources: %d", len(loaded.Sources))
	}
	for i, cfg := range loaded.Configs {
		if cfg.ID != configs[i].ID || cfg.SourceRef == "" || !bytes.Equal(cfg.SourceJSON, loaded.Sources[cfg.SourceRef]) {
			t.Fatalf("source or runtime ID lost for config %d", i)
		}
		if &cfg.SourceJSON[0] != &loaded.Configs[0].SourceJSON[0] {
			t.Fatal("loaded configs do not share source bytes")
		}
	}
	if err := m.save(loaded); err != nil {
		t.Fatal(err)
	}
	again, err := m.Get(sub.ID)
	if err != nil || len(again.Sources) != 1 {
		t.Fatalf("resave lost shared source: %v", err)
	}
}

// No request may finish until every kind of config has reached the target.
// This catches both a serial profile loop and a process-global single helper slot.
func TestLatencyMixRunsInParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	arrived := make(chan struct{}, 32)
	release := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	}))
	defer target.Close()
	defer cancel()
	m := newTestManager(t, nil)
	s := &Subscription{ID: newID(), Name: "parallel"}
	for i := range 8 {
		c := Config{ID: fmt.Sprintf("c%d", i), Outbound: json.RawMessage(`{"protocol":"freedom"}`)}
		if i > 0 {
			c.Profile = &OutboundProfile{Outbounds: []json.RawMessage{c.Outbound}}
		}
		s.Configs = append(s.Configs, c)
	}
	if err := m.save(s); err != nil {
		t.Fatal(err)
	}
	// Profiles enter the managed engine path, while c0 uses a bare outbound.
	m.BuildProbeProfile = func(c Config) ([]byte, error) {
		return []byte(`{"outbounds":[{"tag":"ok","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}],"routing":{"rules":[{"network":"tcp,udp","outboundTag":"ok"}]}}`), nil
	}
	done := make(chan error, 1)
	got := map[string]Latency{}
	go func() {
		done <- m.TestLatency(ctx, s.ID, nil, target.URL, nil, func(id string, l Latency) { got[id] = l })
	}()
	for i := range len(s.Configs) {
		select {
		case <-arrived:
		case err := <-done:
			t.Fatalf("test ended before all configs arrived: %v; results=%+v", err, got)
		case <-ctx.Done():
			cancel()
			<-done
			t.Fatalf("configs did not reach target concurrently before any request completed; arrived=%d results=%+v", i, got)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(got) != len(s.Configs) {
		t.Fatalf("got %d results", len(got))
	}
	for id, l := range got {
		if l.Error != "" {
			t.Errorf("%s: %s", id, l.Error)
		}
	}
}

func TestConcurrentAlterIsNotOverwrittenByOlderRefresh(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var count atomic.Int32
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if count.Add(1) == 2 {
			close(started)
			<-release
		}
		_, _ = w.Write([]byte(trojanWS))
	}))
	defer oldSrv.Close()
	newProviderServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(ssLink()))
	}))
	defer newProviderServer.Close()

	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), oldSrv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Update(context.Background(), s.ID)
		done <- err
	}()
	<-started
	newURL := newProviderServer.URL
	if _, err := m.Alter(context.Background(), s.ID, nil, &newURL, nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != newURL || len(got.Configs) != 1 || got.Configs[0].Protocol == "trojan" {
		t.Fatalf("stale refresh overwrote newer URL: urlChanged=%v configs=%+v", got.URL == newURL, got.Configs)
	}
}

func TestStaleRefreshFailureDoesNotMarkNewURL(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var count atomic.Int32
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if count.Add(1) == 2 {
			close(started)
			<-release
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(trojanWS))
	}))
	defer oldSrv.Close()
	newProviderServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(ssLink()))
	}))
	defer newProviderServer.Close()

	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), oldSrv.URL, "mine", 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Update(context.Background(), s.ID)
		done <- err
	}()
	<-started
	newURL := newProviderServer.URL
	if _, err := m.Alter(context.Background(), s.ID, nil, &newURL, nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	got, err := m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastError != "" || got.URL != newURL || len(got.Configs) == 0 || got.Configs[0].Protocol == "trojan" {
		t.Fatalf("stale failed refresh polluted newer subscription: %+v", got)
	}
}

// A refresh that takes longer than another change must still be saved, unless that change
// brought newer servers.
func TestRefreshIsSavedDespiteAnotherChange(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		during func(t *testing.T, m *Manager, id string)
	}{
		{"failed refresh", func(t *testing.T, m *Manager, id string) {
			if _, err := m.Update(ctx, id); !errors.Is(err, ErrFetch) {
				t.Errorf("the other refresh = %v, want ErrFetch", err)
			}
		}},
		{"rename", func(t *testing.T, m *Manager, id string) {
			name := "renamed"
			if _, err := m.Alter(ctx, id, &name, nil, nil); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch count.Add(1) {
				case 1:
					_, _ = w.Write([]byte(trojanWS))
				case 2:
					close(started)
					<-release
					_, _ = w.Write([]byte(links()))
				default:
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer srv.Close()
			m := newTestManager(t, nil)
			s, err := m.Add(ctx, srv.URL, "mine", 0)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := m.Update(ctx, s.ID)
				done <- err
			}()
			<-started
			tc.during(t, m, s.ID)
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			got, err := m.Get(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Configs) != 4 || got.LastError != "" {
				t.Fatalf("stored %d configs with error %q, want the 4 the provider served", len(got.Configs), got.LastError)
			}
			if tc.name == "rename" && got.Name != "renamed" {
				t.Fatalf("name = %q, the refresh undid the rename", got.Name)
			}
		})
	}
}

func TestActiveUsesSubscriptionConfigWhenActiveCopyCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not block writes the same way")
	}
	dir := t.TempDir()
	activeDir := filepath.Join(dir, "active")
	if err := os.MkdirAll(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(filepath.Join(dir, "subscriptions"), filepath.Join(activeDir, "active.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	oldOut := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"old.example.com","port":443,"password":"x"}]}}`)
	newOut := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"new.example.com","port":443,"password":"x"}]}}`)
	s := &Subscription{ID: newID(), Name: "feed", Configs: []Config{{ID: "aaaaaaaaaaaa", Name: "Node", Outbound: oldOut}}}
	m.mu.Lock()
	err = m.save(s)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetActive(s.Configs[0].Active(s.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(activeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(activeDir, 0o700) })

	// The subscription has rotated its settings while the active copy write fails.
	s.Configs[0].Outbound = newOut
	s.revision++
	m.mu.Lock()
	err = m.save(s)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	active, err := m.Active()
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(active.Outbound, newOut) {
		t.Fatalf("Active used stale saved copy: %s", active.Outbound)
	}
	m.mu.Lock()
	disk, err := m.readActive()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(disk.Outbound, oldOut) {
		t.Fatal("test fixture did not keep the on-disk active copy stale")
	}

	if err := os.Chmod(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Active(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	disk, err = m.readActive()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(disk.Outbound, newOut) {
		t.Fatalf("Active did not persist the repaired copy: %s", disk.Outbound)
	}
}

func TestConfigsChangedIgnoresStaleSnapshot(t *testing.T) {
	ctx := context.Background()
	m := newTestManager(t, nil)
	oldOut := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"old.example.com","port":443,"password":"x"}]}}`)
	newOut := json.RawMessage(`{"protocol":"trojan","settings":{"servers":[{"address":"new.example.com","port":443,"password":"x"}]}}`)
	s := &Subscription{ID: newID(), Name: "feed", Configs: []Config{{ID: "aaaaaaaaaaaa", Name: "Node", Outbound: oldOut}}}
	m.mu.Lock()
	err := m.save(s)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetActive(s.Configs[0].Active(s.ID)); err != nil {
		t.Fatal(err)
	}
	stale := cloneSub(s)

	newer := cloneSub(s)
	newer.revision++
	newer.Configs[0].Outbound = newOut
	m.mu.Lock()
	err = m.save(newer)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetActive(newer.Configs[0].Active(s.ID)); err != nil {
		t.Fatal(err)
	}

	m.configsChanged(ctx, stale, false)
	m.mu.Lock()
	active, err := m.readActive()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(active.Outbound, newOut) {
		t.Fatalf("stale configsChanged overwrote newer active copy: %s", active.Outbound)
	}
}
