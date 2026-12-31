package doctor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	"golang.org/x/net/dns/dnsmessage"
)

// seams restores every package-level seam after the test.
func seams(t *testing.T) {
	t.Helper()
	oldListen, oldLookup, oldRead := listen, lookupHost, readFile
	oldConfig, oldProbe := configDir, probeProxy
	oldRegistry, oldTimeout := registry, checkTimeout
	oldQuery, oldTailscaleUp, oldTailscaleResolver, oldTailscaleEnabled := queryDNS, tailscaleUp, tailscaleResolver, tailscaleDNSEnabled
	t.Cleanup(func() {
		listen, lookupHost, readFile = oldListen, oldLookup, oldRead
		configDir, probeProxy, registry, checkTimeout = oldConfig, oldProbe, oldRegistry, oldTimeout
		queryDNS, tailscaleUp, tailscaleResolver, tailscaleDNSEnabled = oldQuery, oldTailscaleUp, oldTailscaleResolver, oldTailscaleEnabled
	})
}

func TestDaemonError(t *testing.T) {
	seams(t)
	if r := checkDaemonError(context.Background(), Env{DaemonRunning: true}); r.State != OK {
		t.Fatalf("no error = %+v, want OK", r)
	}
	if r := checkDaemonError(context.Background(), Env{DaemonRunning: true, Power: true, LastError: "proxy: bind: address already in use"}); r.State != Fail {
		t.Fatalf("connected with error = %+v, want Fail", r)
	}
	if r := checkDaemonError(context.Background(), Env{DaemonRunning: true, LastError: "proxy: bind: address already in use"}); r.State != Warn {
		t.Fatalf("idle with error = %+v, want Warn", r)
	}
	if r := checkDaemonError(context.Background(), Env{DaemonRunning: true, AlwaysOnProxy: true, LastError: "proxy: bind: address already in use"}); r.State != Fail {
		t.Fatalf("always-on proxy with error = %+v, want Fail", r)
	}
	if r := checkDaemonError(context.Background(), Env{DaemonRunning: true, LastError: "proxy: bind: address already in use"}); !strings.Contains(r.Detail, "address already in use") {
		t.Fatalf("the daemon's own words must appear: %+v", r)
	}
}

func TestXrayIdleAndBroken(t *testing.T) {
	seams(t)
	if r := checkXray(context.Background(), Env{DaemonRunning: true, Power: false}); r.State != Skip {
		t.Fatalf("idle daemon = %+v, want Skip", r)
	}
	if r := checkXray(context.Background(), Env{DaemonRunning: true, Power: true, XrayRunning: false}); r.State != Fail {
		t.Fatalf("connected without Xray = %+v, want Fail", r)
	}
	// Always-on proxy keeps Xray running while masir itself is off, so a
	// missing core there is a failure, not an idle daemon.
	if r := checkXray(context.Background(), Env{DaemonRunning: true, AlwaysOnProxy: true}); r.State != Fail {
		t.Fatalf("always-on proxy without Xray = %+v, want Fail", r)
	}
	if r := checkXray(context.Background(), Env{DaemonRunning: true, AlwaysOnProxy: true, XrayRunning: true}); r.State != OK {
		t.Fatalf("always-on proxy running = %+v, want OK", r)
	}
	if r := checkXray(context.Background(), Env{DaemonRunning: true, Power: true, XrayRunning: true, XrayVersion: "26.1.1"}); r.State != OK {
		t.Fatalf("running = %+v, want OK", r)
	}
}

func TestVersionsSkew(t *testing.T) {
	seams(t)
	if r := checkVersions(context.Background(), Env{DaemonRunning: true, ClientVersion: "0.1.10", DaemonVersion: "0.1.9"}); r.State != Warn {
		t.Fatalf("skew = %+v, want Warn", r)
	}
	if r := checkVersions(context.Background(), Env{DaemonRunning: true, ClientVersion: "0.1.10", DaemonVersion: "0.1.10"}); r.State != OK {
		t.Fatalf("same version = %+v, want OK", r)
	}
	if r := checkVersions(context.Background(), Env{DaemonRunning: false}); r.State != Skip {
		t.Fatalf("daemon down = %+v, want Skip", r)
	}
}

func TestProxyPortStates(t *testing.T) {
	seams(t)
	free := func(string, string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	busy := func(string, string) (net.Listener, error) { return nil, errors.New("bind: address already in use") }
	cases := []struct {
		name     string
		listen   func(string, string) (net.Listener, error)
		xray     bool
		want     State
		inDetail string
	}{
		{"xray up, port taken", busy, true, OK, "in use by masir"},
		{"xray up, port free", free, true, Warn, "nothing is listening"},
		{"xray down, port free", free, false, OK, "is free"},
		{"xray down, port taken", busy, false, Fail, "Another process holds"},
	}
	for _, c := range cases {
		listen = c.listen
		r := checkProxyPort(context.Background(), Env{DaemonRunning: true, ProxyAddress: "127.0.0.1:10808", XrayRunning: c.xray})
		if r.State != c.want || !strings.Contains(r.Detail, c.inDetail) {
			t.Errorf("%s: %+v, want state %v containing %q", c.name, r, c.want, c.inDetail)
		}
		if r.State != OK && r.Fix == "" {
			t.Errorf("%s: a problem without a fix: %+v", c.name, r)
		}
	}
}

func TestProxyPortBindErrors(t *testing.T) {
	seams(t)
	listen = func(string, string) (net.Listener, error) {
		return nil, errors.New("bind: permission denied")
	}
	r := checkProxyPort(context.Background(), Env{DaemonRunning: true, ProxyAddress: "127.0.0.1:10808"})
	if r.State != Skip || !strings.Contains(r.Detail, "could not be tested") {
		t.Fatalf("permission error = %+v, want Skip naming the real failure", r)
	}
	if strings.Contains(r.Detail, "Another process") {
		t.Fatalf("a permission error must not blame another process: %+v", r)
	}
	for _, msg := range []string{
		"listen tcp 127.0.0.1:10808: bind: address already in use",
		"bind: Only one usage of each socket address is normally permitted.",
	} {
		if !portInUse(errors.New(msg)) {
			t.Errorf("%q not recognised as a port conflict", msg)
		}
	}
	if portInUse(errors.New("bind: permission denied")) {
		t.Error("permission denied recognised as a port conflict")
	}
}

func TestStatusUnknown(t *testing.T) {
	seams(t)
	env := Env{DaemonRunning: true, StatusError: "context deadline exceeded"}
	if r := checkDaemon(context.Background(), env); r.State != Fail || !strings.Contains(r.Detail, "does not answer its status request") {
		t.Fatalf("daemon = %+v, want Fail", r)
	}
	for name, r := range map[string]Result{
		"versions":     checkVersions(context.Background(), env),
		"daemon-error": checkDaemonError(context.Background(), env),
		"xray":         checkXray(context.Background(), env),
		"proxy-reach":  checkProxyReach(context.Background(), env),
	} {
		if r.State != Skip {
			t.Errorf("%s with unknown status = %+v, want Skip", name, r)
		}
	}
	listen = func(string, string) (net.Listener, error) { return nil, errors.New("bind: address already in use") }
	env.ProxyAddress = "127.0.0.1:10808"
	if r := checkProxyPort(context.Background(), env); r.State != Warn || !strings.Contains(r.Detail, "owner cannot be told") {
		t.Fatalf("port with unknown status = %+v, want Warn that does not guess the owner", r)
	}
}

func TestProxyReach(t *testing.T) {
	seams(t)
	probeProxy = func(context.Context, string) (int, time.Duration, error) {
		return 0, 50 * time.Millisecond, errors.New("connection refused")
	}
	if r := checkProxyReach(context.Background(), Env{DaemonRunning: true, ProxyAddress: "127.0.0.1:10808", XrayRunning: true}); r.State != Warn {
		t.Fatalf("failed request = %+v, want Warn", r)
	}
	probeProxy = func(context.Context, string) (int, time.Duration, error) { return 204, 120 * time.Millisecond, nil }
	if r := checkProxyReach(context.Background(), Env{DaemonRunning: true, ProxyAddress: "127.0.0.1:10808", XrayRunning: true}); r.State != OK || !strings.Contains(r.Detail, "120 ms") {
		t.Fatalf("good request = %+v, want OK with the timing", r)
	}
	// allowLan reports 0.0.0.0, which is not a destination a client can dial.
	probed := ""
	probeProxy = func(_ context.Context, addr string) (int, time.Duration, error) {
		probed = addr
		return 204, 120 * time.Millisecond, nil
	}
	if r := checkProxyReach(context.Background(), Env{DaemonRunning: true, ProxyAddress: "0.0.0.0:10808", XrayRunning: true}); r.State != OK || probed != "127.0.0.1:10808" {
		t.Fatalf("allowLan probe = %+v via %q, want 127.0.0.1", r, probed)
	}
	if got := probeHost("[::]:10808"); got != "127.0.0.1:10808" {
		t.Fatalf("probeHost([::]:10808) = %q", got)
	}
}

func TestDNS(t *testing.T) {
	seams(t)
	lookupHost = func(context.Context, string) ([]string, error) { return nil, errors.New("timeout") }
	if r := checkDNS(context.Background(), Env{}); r.State != Fail {
		t.Fatalf("failed lookup = %+v, want Fail", r)
	}
	lookupHost = func(context.Context, string) ([]string, error) { return []string{"93.184.216.34"}, nil }
	if r := checkDNS(context.Background(), Env{}); r.State != OK {
		t.Fatalf("ok lookup = %+v, want OK", r)
	}
}

func TestDNSQuery(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 512)
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		var q dnsmessage.Message
		if q.Unpack(buf[:n]) != nil {
			return
		}
		resp := dnsmessage.Message{
			Header:    dnsmessage.Header{Response: true, RCode: dnsmessage.RCodeSuccess},
			Questions: q.Questions,
		}
		b, _ := resp.Pack()
		_, _ = pc.WriteTo(b, addr)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := dnsQuery(ctx, pc.LocalAddr().String(), "example.com"); err != nil {
		t.Fatalf("dnsQuery = %v", err)
	}
}

func TestLocalDNS(t *testing.T) {
	seams(t)
	if r := checkLocalDNS(context.Background(), Env{}); r.State != Skip {
		t.Fatalf("tunnel off = %+v, want Skip", r)
	}
	queryDNS = func(_ context.Context, server, host string) error {
		if server != localdns.ListenAddress() || host != dnsProbeHost {
			t.Errorf("query = %s %s, want %s %s", server, host, localdns.ListenAddress(), dnsProbeHost)
		}
		return errors.New("connection refused")
	}
	env := Env{DaemonRunning: true, TunRunning: true}
	r := checkLocalDNS(context.Background(), env)
	if r.State != Fail || !strings.Contains(r.Detail, "did not answer") || r.Fix == "" {
		t.Fatalf("unanswered = %+v, want Fail with a fix", r)
	}
	queryDNS = func(context.Context, string, string) error { return nil }
	r = checkLocalDNS(context.Background(), env)
	if r.State != OK || r.Summary != localdns.ListenAddress() {
		t.Fatalf("answering = %+v, want OK naming the address", r)
	}
}

func TestTailscaleDNS(t *testing.T) {
	seams(t)
	tailscaleUp = func() bool { return false }
	if r := checkTailscaleDNS(context.Background(), Env{}); r.State != Skip || !strings.Contains(r.Detail, "Tailscale is not running") {
		t.Fatalf("no Tailscale = %+v, want Skip", r)
	}
	tailscaleUp = func() bool { return true }
	if r := checkTailscaleDNS(context.Background(), Env{}); r.State != Skip || !strings.Contains(r.Detail, "tunnel is off") {
		t.Fatalf("Tailscale without tunnel = %+v, want Skip", r)
	}
	lookupHost = func(context.Context, string) ([]string, error) { return []string{"192.0.2.1"}, nil }
	tailscaleDNSEnabled = func(context.Context) (bool, bool) { return true, true }
	var queried string
	queryDNS = func(_ context.Context, server, host string) error {
		queried = server
		if host != dnsProbeHost {
			t.Errorf("host = %q, want %q", host, dnsProbeHost)
		}
		return nil
	}
	env := Env{DaemonRunning: true, TunRunning: true}
	r := checkTailscaleDNS(context.Background(), env)
	if r.State != OK || queried != tailscaleResolver || !strings.Contains(r.Summary, "OS DNS") {
		t.Fatalf("hand-off = %+v (queried %q), want OK naming endpoint and OS DNS", r, queried)
	}
	queryDNS = func(context.Context, string, string) error {
		return &dnsRCodeError{rcode: dnsmessage.RCodeServerFailure}
	}
	r = checkTailscaleDNS(context.Background(), env)
	if r.State != OK || strings.Contains(r.Detail, "use masir") || !strings.Contains(r.Detail, "answered with") {
		t.Fatalf("RCode reply = %+v, want OK describing endpoint health only", r)
	}
	queryDNS = func(context.Context, string, string) error { return errors.New("i/o timeout") }
	r = checkTailscaleDNS(context.Background(), env)
	if r.State != Warn || !strings.Contains(r.Detail, "did not answer") || r.Fix == "" {
		t.Fatalf("enabled Tailscale DNS without an answer = %+v, want Warn with a fix", r)
	}
	tailscaleDNSEnabled = func(context.Context) (bool, bool) { return false, true }
	queryDNS = func(context.Context, string, string) error {
		t.Fatal("queried Tailscale DNS while it is disabled")
		return nil
	}
	r = checkTailscaleDNS(context.Background(), env)
	if r.State != Skip || !strings.Contains(r.Detail, "disabled") {
		t.Fatalf("disabled Tailscale DNS = %+v, want Skip", r)
	}
	tailscaleDNSEnabled = func(context.Context) (bool, bool) { return false, false }
	queryDNS = func(context.Context, string, string) error { return errors.New("i/o timeout") }
	r = checkTailscaleDNS(context.Background(), env)
	if r.State != Skip {
		t.Fatalf("unknown Tailscale DNS state without an answer = %+v, want Skip", r)
	}
	lookupHost = func(context.Context, string) ([]string, error) { return nil, errors.New("timeout") }
	queryDNS = func(context.Context, string, string) error {
		t.Fatal("queried endpoint after the OS resolver failed")
		return nil
	}
	r = checkTailscaleDNS(context.Background(), env)
	if r.State != Fail || r.Fix == "" {
		t.Fatalf("broken OS resolver = %+v, want Fail with a fix", r)
	}
}

func TestTunnel(t *testing.T) {
	seams(t)
	if r := checkTunnel(context.Background(), Env{TunRunning: false}); r.State != Skip {
		t.Fatalf("off = %+v, want Skip", r)
	}
	// The loopback address exists on every platform, so it stands in for a
	// gateway that is really there.
	if r := checkTunnel(context.Background(), Env{TunRunning: true, TunGateway: "127.0.0.1/24"}); r.State != OK {
		t.Fatalf("present gateway = %+v, want OK", r)
	}
	if r := checkTunnel(context.Background(), Env{TunRunning: true, TunGateway: "203.0.113.7/24"}); r.State != Fail {
		t.Fatalf("missing gateway = %+v, want Fail", r)
	}
}

func TestRouting(t *testing.T) {
	seams(t)
	dir := t.TempDir()
	configDir = func() (string, error) { return dir, nil }
	if r := checkRouting(context.Background(), Env{}); r.State != Skip {
		t.Fatalf("no file = %+v, want Skip", r)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkRouting(context.Background(), Env{}); r.State != Fail {
		t.Fatalf("broken file = %+v, want Fail", r)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing.json"), []byte(`{"rules":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkRouting(context.Background(), Env{}); r.State != OK {
		t.Fatalf("valid file = %+v, want OK", r)
	}
	// Valid JSON that the daemon's loader would still reject.
	for _, broken := range []string{
		`{"rules":42}`,
		`{"rules":[1]}`,
		`{"rules":"x"}`,
		`{"rules":[null]}`,
		`{"rules":[{"tag":123}]}`,
		`{"rules":[{"target":5}]}`,
		`{"rules":[{"disabled":"yes"}]}`,
		`{"rules":[{"target":{"kind":5}}]}`,
		`{"rules":[{"target":{"subscriptionId":7}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "routing.json"), []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := checkRouting(context.Background(), Env{}); r.State != Fail {
			t.Errorf("%s = %+v, want Fail", broken, r)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "routing.json"), []byte(
		`{"rules":[{"tag":"direct-web","match":{"domain":["example.com"]},"target":{"kind":"direct"},"disabled":false}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkRouting(context.Background(), Env{}); r.State != OK {
		t.Fatalf("valid typed rule = %+v, want OK", r)
	}
}

func TestRunCancelledDoesNotReadMutableTimeout(t *testing.T) {
	seams(t)
	var workers sync.WaitGroup
	registry = func() []Check {
		checks := make([]Check, 64)
		workers.Add(len(checks))
		for i := range checks {
			checks[i] = Check{Run: func(context.Context, Env) Result {
				defer workers.Done()
				return Result{State: OK}
			}}
		}
		return checks
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	Run(ctx, Env{})
	// A cancelled run can return before its workers start. Restoring a test
	// seam must not race with those workers reading the run's configuration.
	checkTimeout = time.Millisecond
	workers.Wait()
}

func TestRunChecksReportsAsTheyLand(t *testing.T) {
	seams(t)
	checkTimeout = time.Second
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSlow := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSlow)
	checks := []Check{
		{ID: "slow", Title: "Slow", Group: "Connection", Run: func(context.Context, Env) Result {
			<-release
			return Result{State: OK, Detail: "slow"}
		}},
		{ID: "fast", Title: "Fast", Group: "Connection", Run: func(context.Context, Env) Result {
			return Result{State: OK, Detail: "fast"}
		}},
	}
	first := make(chan int, 1)
	done := make(chan []Report, 1)
	var calls []int
	go func() {
		done <- RunChecks(context.Background(), checks, Env{}, func(i int, r Result) {
			calls = append(calls, i)
			select {
			case first <- i:
			default:
			}
		})
	}()
	// The fast check must reach the caller while the slow one is still running,
	// which is what lets the live view fill in independently.
	select {
	case i := <-first:
		if i != 1 {
			t.Fatalf("first callback = check %d, want the fast check", i)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("no result arrived before the slow check finished")
	}
	releaseSlow()
	reports := <-done
	if len(reports) != 2 || reports[0].ID != "slow" || reports[1].ID != "fast" {
		t.Fatalf("reports = %+v, want registration order", reports)
	}
	if len(calls) != 2 || calls[0] != 1 || calls[1] != 0 {
		t.Fatalf("callbacks = %v, want completion order [1 0]", calls)
	}
}

func TestRunOrderPanicAndWorst(t *testing.T) {
	seams(t)
	checkTimeout = 150 * time.Millisecond
	registry = func() []Check {
		return []Check{
			{ID: "first", Title: "First", Group: "Connection", Run: func(context.Context, Env) Result { return Result{State: OK, Detail: "fine"} }},
			{ID: "boom", Title: "Boom", Group: "Connection", Run: func(context.Context, Env) Result { panic("boom") }},
			{ID: "stuck", Title: "Stuck", Group: "Connection", Run: func(context.Context, Env) Result {
				// Deliberately ignores its context: a syscall that cannot be
				// interrupted must not hang the command.
				time.Sleep(2 * time.Second)
				return Result{State: OK, Detail: "late"}
			}},
		}
	}
	start := time.Now()
	reports := Run(context.Background(), Env{})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Run took %s, want it bounded by the timeout", elapsed)
	}
	if len(reports) != 3 || reports[0].ID != "first" || reports[1].ID != "boom" {
		t.Fatalf("reports = %+v, want registration order", reports)
	}
	if reports[1].State != Fail || !strings.Contains(reports[1].Detail, "crashed") {
		t.Fatalf("panic guard = %+v", reports[1])
	}
	if reports[2].State != Skip || !strings.Contains(reports[2].Detail, "did not finish") {
		t.Fatalf("stuck check = %+v, want a skip, not a failure", reports[2])
	}
	if got := Worst(reports); got != Fail {
		t.Fatalf("worst = %v, want Fail", got)
	}
}

// Every registered check must carry a title and say something in every state;
// a silent check is worse than no check.
func TestEveryCheckSpeaks(t *testing.T) {
	seams(t)
	for _, c := range Checks() {
		if c.ID == "" || c.Title == "" || c.Run == nil || c.Group == "" {
			t.Errorf("incomplete check: %+v", c)
			continue
		}
		r := c.Run(context.Background(), Env{})
		if r.Detail == "" {
			t.Errorf("%s: empty detail in state %v", c.ID, r.State)
		}
		if r.State == OK && r.Summary == "" {
			t.Errorf("%s: a passing result needs a short summary for the compact row", c.ID)
		}
		if (r.State == Fail || r.State == Warn) && r.Fix == "" {
			t.Errorf("%s: %v without a fix", c.ID, r.State)
		}
	}
}
