package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/egoist/mygo"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// mygoGet is the updater's one way to the network: it fetches the feed, the deltas and
// the archives with it, for Update.Install and the patched InstallWithPrepared alike.
// Check itself is off outside a published build, so tests call this instead.
//
//go:linkname mygoGet github.com/egoist/mygo.httpGet
func mygoGet(ctx context.Context, url string) (io.ReadCloser, error)

const (
	feedURL    = "https://example.com/feed.json" // a name httptest's certificate covers
	archiveURL = "https://example.com/app.tar.gz"
)

// updateNet is a release host, and whether this machine reaches it by itself.
type updateNet struct {
	*httptest.Server
	blocked atomic.Bool
	direct  atomic.Int32 // connections not made through a proxy
	refuse  atomic.Int32 // the status the next request gets instead of an answer
	archive []byte
	started chan struct{} // half of a /slow download is sent
	system  *http.Transport
}

func newUpdateNet(t *testing.T) *updateNet {
	n := &updateNet{archive: bytes.Repeat([]byte("masir"), 1<<16), started: make(chan struct{}, 1)}
	n.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := n.refuse.Swap(0); code != 0 {
			http.Error(w, "rate limited", int(code))
			return
		}
		switch r.URL.Path {
		case "/feed.json": // as GitHub's latest release does
			http.Redirect(w, r, "/v1/feed.json", http.StatusFound)
		case "/v1/feed.json":
			io.WriteString(w, "feed")
		case "/app.tar.gz":
			w.Write(n.archive)
		case "/slow":
			w.Write(n.archive)
			w.(http.Flusher).Flush()
			n.started <- struct{}{}
			<-r.Context().Done()
		case "/plain":
			http.Redirect(w, r, "http://example.com/feed.json", http.StatusFound)
		}
	}))
	t.Cleanup(n.Close)
	n.system = &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: n.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		// A connection for each request, so that each one shows the path it took.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "example.com:443" {
				if n.blocked.Load() {
					return nil, errors.New("dial tcp: network is unreachable")
				}
				n.direct.Add(1)
				addr = n.Listener.Addr().String()
			}
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
	}
	return n
}

// fakeProxy is Masir's local port: it takes CONNECT, and reaches the release host.
type fakeProxy struct {
	*httptest.Server
	mu    sync.Mutex
	conns []net.Conn
	seen  int
}

func newFakeProxy(t *testing.T, n *updateNet) *fakeProxy {
	p := &fakeProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "example.com:443" {
			t.Errorf("the proxy got %s %s", r.Method, r.Host)
		}
		up, err := net.Dial("tcp", n.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		down, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		p.mu.Lock()
		p.seen++
		p.conns = append(p.conns, up, down)
		p.mu.Unlock()
		io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { io.Copy(up, down); up.Close() }()
		go func() { io.Copy(down, up); down.Close() }()
	}))
	t.Cleanup(p.stop)
	return p
}

// stop is a daemon going away: the port closes, and what it carried breaks.
func (p *fakeProxy) stop() {
	p.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *fakeProxy) carried() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen
}

func proxyStatus(f *fakeDaemon, p *fakeProxy, running bool) *pb.Status {
	_, port, _ := net.SplitHostPort(p.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	set := &pb.Settings{Power: running, ProxyPort: uint32(n), AllowLan: true}
	st := &pb.Status{Version: f.status.GetVersion(), Settings: set, XrayRunning: running, ProxyRunning: running}
	if running {
		st.ProxyAddress = net.JoinHostPort("0.0.0.0", port)
	}
	return st
}

// proxyUpdater is an app whose updater MyGo runs through n.
func proxyUpdater(t *testing.T, n *updateNet) (*app, *fakeDaemon, *updateTransport) {
	f := ukServers()
	a := newTestApp(f)
	rt := newUpdateTransport(&a.localProxy, n.system)
	mygo.Updater.SetHTTPClient(&http.Client{Transport: rt})
	t.Cleanup(func() { mygo.Updater.SetHTTPClient(nil) })
	return a, f, rt
}

func fetchUpdate(t *testing.T, url, want string) {
	t.Helper()
	body, err := mygoGet(t.Context(), url)
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	defer body.Close()
	if got, err := io.ReadAll(body); err != nil || string(got) != want {
		t.Fatalf("%s: %d bytes, %v", url, len(got), err)
	}
}

// roundTrip is one try, without the waits MyGo puts between its own.
func roundTrip(t *testing.T, rt http.RoundTripper, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err == nil {
		t.Cleanup(func() { resp.Body.Close() })
	}
	return resp, err
}

func TestAppUpdateFollowsTheRunningProxy(t *testing.T) {
	n := newUpdateNet(t)
	a, f, _ := proxyUpdater(t, n)
	fetch := func(step string, p *fakeProxy, through bool) {
		t.Helper()
		direct, carried := n.direct.Load(), p.carried()
		fetchUpdate(t, feedURL, "feed")
		fetchUpdate(t, archiveURL, string(n.archive))
		direct, carried = n.direct.Load()-direct, p.carried()-carried
		// The feed and its redirect, then the archive.
		if through && (direct != 0 || carried != 3) || !through && (direct != 3 || carried != 0) {
			t.Fatalf("%s: %d direct and %d proxied connections", step, direct, carried)
		}
	}
	p := newFakeProxy(t, n)
	fetch("before a proxy runs", p, false)
	a.applyStatus(proxyStatus(f, p, true))
	fetch("connected", p, true)
	a.applyStatus(proxyStatus(f, p, false))
	fetch("disconnected", p, false)
	a.applyStatus(proxyStatus(f, p, true))
	n.blocked.Store(true)
	fetch("connected, and the host is blocked", p, true)

	p.stop()
	a.setUnreachable()
	n.blocked.Store(false)
	fetch("the daemon restarts", p, false)
	next := newFakeProxy(t, n) // on another port
	a.applyStatus(proxyStatus(f, next, false))
	fetch("the new daemon has no proxy yet", next, false)
	a.applyStatus(proxyStatus(f, next, true))
	n.blocked.Store(true)
	fetch("the new daemon's proxy runs", next, true)
}

// Without Masir's proxy the updater takes the proxy the system or the environment says.
func TestAppUpdateKeepsTheSystemProxyWhenDisconnected(t *testing.T) {
	n := newUpdateNet(t)
	n.blocked.Store(true)
	system := newFakeProxy(t, n)
	addr, _ := url.Parse(system.URL)
	n.system.Proxy = http.ProxyURL(addr)
	a, f, _ := proxyUpdater(t, n)
	fetchUpdate(t, archiveURL, string(n.archive))
	if system.carried() != 1 {
		t.Fatal("the system's proxy was not used")
	}
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	fetchUpdate(t, archiveURL, string(n.archive))
	if system.carried() != 1 || p.carried() != 1 {
		t.Fatal("Masir's running proxy was not used")
	}
}

// The status that reports the proxy is also the one that asks the feed.
func TestFeedCheckUsesTheProxyItsStatusReports(t *testing.T) {
	n := newUpdateNet(t)
	n.blocked.Store(true)
	a, f, _ := proxyUpdater(t, n)
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })
	appUpdatesEnabled = func() bool { return true }
	checks := 0
	checkAppUpdate = func(ctx context.Context) (*mygo.Update, error) {
		checks++
		body, err := mygoGet(ctx, feedURL)
		if err != nil {
			t.Errorf("feed: %v", err)
			return nil, err
		}
		return nil, body.Close()
	}
	a.updates.state = updateState{}
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	if checks != 1 || p.carried() != 2 {
		t.Fatalf("%d checks, %d proxied connections", checks, p.carried())
	}
}

// The proxy stopped, and no status has said so yet.
func TestAppUpdateFallsBackWhenTheProxyIsGone(t *testing.T) {
	n := newUpdateNet(t)
	a, f, rt := proxyUpdater(t, n)
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	p.stop()
	fetchUpdate(t, feedURL, "feed")

	// With nowhere to fall back to it fails at once, and works again with the proxy.
	n.blocked.Store(true)
	if _, err := roundTrip(t, rt, archiveURL); err == nil || !strings.Contains(err.Error(), "network is unreachable") || !strings.Contains(err.Error(), "Masir's proxy") {
		t.Fatalf("both paths down: %v", err)
	}
	next := newFakeProxy(t, n)
	a.setUnreachable()
	a.applyStatus(proxyStatus(f, next, true))
	fetchUpdate(t, archiveURL, string(n.archive))
	if next.carried() != 1 {
		t.Fatal("the restarted daemon's proxy was not used")
	}
}

// The daemon comes back while a request is failing without it.
func TestAppUpdateTakesAProxyThatStartsMeanwhile(t *testing.T) {
	n := newUpdateNet(t)
	p := newFakeProxy(t, n)
	var start func()
	n.system.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "example.com:443" {
			start()
			return nil, errors.New("dial tcp: network is unreachable")
		}
		return new(net.Dialer).DialContext(ctx, network, addr)
	}
	a, f, rt := proxyUpdater(t, n)
	start = func() { a.applyStatus(proxyStatus(f, p, true)) }
	if _, err := roundTrip(t, rt, archiveURL); err != nil || p.carried() != 1 {
		t.Fatalf("%v, %d proxied connections", err, p.carried())
	}
}

// A server that takes connections and answers nothing must not cost every redirect of
// a check the whole wait, and must not keep an update from someone who can reach GitHub.
func TestAppUpdateLeavesADeadServer(t *testing.T) {
	n := newUpdateNet(t)
	a, f, rt := proxyUpdater(t, n)
	rt.wait = time.Second // also what the path that works gets, so not too short for -race
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hung.Close()
	var tries atomic.Int32
	go func() {
		for {
			c, err := hung.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			tries.Add(1)
		}
	}()
	dead := &fakeProxy{Server: &httptest.Server{Listener: hung}}
	a.applyStatus(proxyStatus(f, dead, true))
	fetchUpdate(t, feedURL, "feed")
	if tries.Load() != 1 || n.direct.Load() != 2 {
		t.Fatalf("%d tries of the dead server, %d direct connections", tries.Load(), n.direct.Load())
	}
	rt.wait = localProxyWait
	// Reconnecting makes it a new proxy, worth trying at once.
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	fetchUpdate(t, archiveURL, string(n.archive))
	if p.carried() != 1 {
		t.Fatal("the new proxy was not used")
	}
	// While it rests, a direct path that fails still brings it back.
	rt.rest(a.localProxy.addr.Load())
	n.blocked.Store(true)
	fetchUpdate(t, archiveURL, string(n.archive))
	if p.carried() != 2 || rt.resting(a.localProxy.addr.Load()) {
		t.Fatal("the resting proxy was not used when the direct path failed")
	}
}

// While the proxy rests, a direct path that connects and then says nothing must leave
// time for the proxy. Without a proxy, a slow direct path keeps all the time MyGo gives.
func TestAppUpdateLeavesAHungDirectPath(t *testing.T) {
	n := newUpdateNet(t)
	a, f, rt := proxyUpdater(t, n)
	rt.wait = 50 * time.Millisecond
	dial := rt.system.DialContext
	rt.system.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		time.Sleep(4 * rt.wait)
		return dial(ctx, network, addr)
	}
	fetchUpdate(t, archiveURL, string(n.archive))
	if n.direct.Load() != 1 {
		t.Fatalf("%d direct connections without a proxy", n.direct.Load())
	}

	rt.system.DialContext = func(context.Context, string, string) (net.Conn, error) {
		c, silent := net.Pipe()
		t.Cleanup(func() { silent.Close() })
		return c, nil
	}
	rt.wait = time.Second // the proxy gets it too, so not too short for -race
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	rt.rest(a.localProxy.addr.Load())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // MyGo's wait, shorter
	defer cancel()
	body, err := mygoGet(ctx, archiveURL)
	if err != nil {
		t.Fatalf("the proxy was not tried: %v", err)
	}
	body.Close()
	if p.carried() != 1 || rt.resting(a.localProxy.addr.Load()) {
		t.Fatal("the resting proxy was not used when the direct path hung")
	}
}

// Many people share a server's address, and GitHub limits its API by address.
func TestAppUpdateAsksDirectlyWhenTheServerIsRefused(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			n := newUpdateNet(t)
			a, f, rt := proxyUpdater(t, n)
			p := newFakeProxy(t, n)
			a.applyStatus(proxyStatus(f, p, true))
			n.refuse.Store(int32(code))
			if resp, err := roundTrip(t, rt, archiveURL); err != nil || resp.StatusCode != http.StatusOK || n.direct.Load() != 1 {
				t.Fatalf("%v, %v, %d direct", resp, err, n.direct.Load())
			}
			rt.rested.Store(nil)
			n.refuse.Store(int32(code))
			n.blocked.Store(true)
			resp, err := roundTrip(t, rt, archiveURL)
			if err != nil || resp.StatusCode != code {
				t.Fatalf("a refusal with no other path: %v, %v", resp, err)
			}
			if b, err := io.ReadAll(resp.Body); err != nil || !strings.Contains(string(b), "rate limited") {
				t.Fatalf("the refusal's body: %q, %v", b, err)
			}
		})
	}
}

// The part that arrived is not joined to another path's: the download fails, and the
// next one starts over, directly here because the daemon is gone.
func TestDownloadCutByARestartFailsAndCanBeRetried(t *testing.T) {
	n := newUpdateNet(t)
	a, f, _ := proxyUpdater(t, n)
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	body, err := mygoGet(t.Context(), "https://example.com/slow")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	<-n.started
	p.stop()
	a.setUnreachable()
	read := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, body); read <- err }()
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("a cut download ended as a complete one")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the download hangs after its proxy stopped")
	}
	fetchUpdate(t, archiveURL, string(n.archive))
}

func TestUpdateProxyKeepsTheSecurityRules(t *testing.T) {
	n := newUpdateNet(t)
	a, f, _ := proxyUpdater(t, n)
	p := newFakeProxy(t, n)
	a.applyStatus(proxyStatus(f, p, true))
	if _, err := mygoGet(t.Context(), "https://example.com/plain"); err == nil || !strings.Contains(err.Error(), "updates need HTTPS") {
		t.Fatalf("a redirect to plain HTTP: %v", err)
	}
	// A certificate nobody trusts is refused on both paths.
	n.system.TLSClientConfig = &tls.Config{}
	strict := newUpdateTransport(&a.localProxy, n.system)
	if _, err := roundTrip(t, strict, archiveURL); err == nil || strings.Count(err.Error(), "certificate") < 2 {
		t.Fatalf("an untrusted certificate: %v", err)
	}
}

func TestLocalProxyURL(t *testing.T) {
	for _, c := range []struct {
		name string
		st   *pb.Status
		want string
	}{
		{"no status", nil, ""},
		{"stopped", &pb.Status{Settings: &pb.Settings{ProxyPort: 7890}}, ""},
		{"running", &pb.Status{ProxyRunning: true, ProxyAddress: "127.0.0.1:7890"}, "http://127.0.0.1:7890"},
		{"allow LAN", &pb.Status{ProxyRunning: true, ProxyAddress: "0.0.0.0:7890"}, "http://127.0.0.1:7890"},
		{"a saved port that isn't applied", &pb.Status{ProxyRunning: true, ProxyAddress: "127.0.0.1:7890", Settings: &pb.Settings{ProxyPort: 9999}}, "http://127.0.0.1:7890"},
		{"no address", &pb.Status{ProxyRunning: true, Settings: &pb.Settings{ProxyPort: 7891}}, "http://127.0.0.1:7891"},
		{"no port", &pb.Status{ProxyRunning: true}, ""},
	} {
		got := ""
		if u := localProxyURL(c.st); u != nil {
			got = u.String()
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
