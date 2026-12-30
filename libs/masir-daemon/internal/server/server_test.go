package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestNullConfigReturnsInvalidArgument(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"rule": func() error {
			_, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "test", RuleJson: "null", Target: "direct"})
			return err
		},
		"inbound": func() error {
			_, err := s.AddInbound(ctx, &pb.AddInboundRequest{Tag: "test", InboundJson: "null"})
			return err
		},
		"outbound": func() error {
			_, err := s.AddOutbound(ctx, &pb.AddOutboundRequest{Tag: "test", OutboundJson: "null"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("got %v, want InvalidArgument", err)
			}
			if _, err := s.ListInbounds(ctx, &pb.ListInboundsRequest{}); err != nil {
				t.Fatalf("server stopped responding after invalid input: %v", err)
			}
		})
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// newTestServer is a booted server in a temp dir, proxy on a free localhost port.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	xc := xray.New("")
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	s.dir = t.TempDir()
	// Cleanups run last-in-first-out: close Xray before TempDir removes the dir,
	// otherwise Windows refuses to delete the still-open xray-error.log.
	t.Cleanup(func() { _ = xc.Close() })
	s.state.Settings.AlwaysOnProxy = false // tests turn Xray on with on(), not by default
	s.state.Settings.AllowLAN = false
	s.state.Settings.ProxyPort = freePort(t)
	m, err := subs.NewManager(filepath.Join(s.dir, "subscriptions"), filepath.Join(s.dir, "active.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	m.OnChange = s.subscriptionsChanged
	m.OnRefresh = s.subscriptionsRefreshed
	s.subs = m
	return s
}

// boot boots s, and shuts it down as the daemon does when the test ends. Without that, a
// start it still means to prepare would build an Xray while the next test starts one, and
// Xray keeps some of what it builds in global variables.
func boot(ctx context.Context, t *testing.T, s *Server, dir string) {
	t.Helper()
	t.Cleanup(s.BeginShutdown)
	if err := s.Boot(ctx, dir); err != nil {
		t.Fatal(err)
	}
}

func trojan(host string) string {
	return fmt.Sprintf(`{"protocol":"trojan","settings":{"servers":[{"address":%q,"port":443,"password":"x"}]},"streamSettings":{"security":"tls"}}`, host)
}

// addSub serves names as one subscription and adds it; returns its id and config ids by name.
func addSub(t *testing.T, s *Server, names ...string) (string, map[string]string) {
	t.Helper()
	var outs []string
	for _, n := range names {
		o := strings.Replace(trojan(strings.ToLower(n)+".example.com"), `{"protocol"`, fmt.Sprintf(`{"tag":%q,"protocol"`, n), 1)
		outs = append(outs, o)
	}
	body := "[" + strings.Join(outs, ",") + "]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: added.Subscription.Id})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, c := range got.Configs {
		ids[c.Name] = c.Id
	}
	return added.Subscription.Id, ids
}

func route(t *testing.T, s *Server, domain string) string {
	t.Helper()
	res, err := s.TestRouting(context.Background(), &pb.TestRoutingRequest{Domain: domain, Port: 443})
	if err != nil {
		t.Fatalf("route %s: %v", domain, err)
	}
	return res.OutboundTag
}

func listening(port uint32) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func on(t *testing.T, s *Server) {
	t.Helper()
	if _, err := s.SetPower(context.Background(), &pb.SetPowerRequest{On: true}); err != nil {
		t.Fatal(err)
	}
}

func TestPowerAndAlwaysOnProxy(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	port := uint32(s.state.Settings.ProxyPort)

	on(t, s)
	if !s.xray.Running() || !listening(port) {
		t.Fatal("power on should bring up xray and the proxy")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "xray.json")); err != nil {
		t.Fatalf("xray.json output: %v", err)
	}

	if _, err := s.SetPower(ctx, &pb.SetPowerRequest{On: false}); err != nil {
		t.Fatal(err)
	}
	if s.xray.Running() || listening(port) {
		t.Fatal("power off without always-on proxy should stop xray")
	}

	yes := true
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{AlwaysOnProxy: &yes}); err != nil {
		t.Fatal(err)
	}
	if !s.xray.Running() || !listening(port) {
		t.Fatal("always-on proxy should run xray with power off")
	}

	saved, err := store.Load(s.dir)
	if err != nil || saved.Settings.Power || !saved.Settings.AlwaysOnProxy {
		t.Fatalf("saved settings = %+v, %v", saved.Settings, err)
	}

	bad := uint32(0)
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ProxyPort: &bad}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("port 0: %v", err)
	}

	level := "info"
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{XrayLogLevel: &level}); err != nil {
		t.Fatal(err)
	}
	if s.state.Settings.XrayLogLevel != "info" {
		t.Fatalf("xray log level = %q", s.state.Settings.XrayLogLevel)
	}
	loud := "loud"
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{XrayLogLevel: &loud}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad log level: %v", err)
	}

	off := false
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{Analytics: &off}); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Load(s.dir)
	if err != nil || saved.Settings.Analytics {
		t.Fatalf("analytics setting = %+v, %v", saved.Settings, err)
	}
}

func TestRulesTargetCustomOutbounds(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	on(t, s)

	if _, err := s.AddOutbound(ctx, &pb.AddOutboundRequest{Tag: "alt", OutboundJson: `{"protocol":"freedom"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "r", RuleJson: `{"domain":["full:a.test"]}`, Target: "outbound:alt"}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "a.test"); got != "alt" {
		t.Fatalf("a.test -> %s, want alt", got)
	}
	if got := route(t, s, "b.test"); got != "direct" {
		t.Fatalf("unruled traffic -> %s, want the direct fallback", got)
	}

	rules, _ := s.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	if len(rules.Rules) != 1 || rules.Rules[0].Target != "outbound:alt" || rules.Rules[0].ResolvedOutboundTag != "alt" {
		t.Fatalf("rules = %v", rules.Rules)
	}

	if _, err := s.RemoveOutbound(ctx, &pb.RemoveOutboundRequest{Tag: "alt"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("removing a rule's target: %v", err)
	}
	for name, req := range map[string]*pb.AddRoutingRequest{
		"bad target":  {RuleTag: "x", RuleJson: `{"domain":["full:x.test"]}`, Target: "elsewhere"},
		"outboundTag": {RuleTag: "x", RuleJson: `{"domain":["full:x.test"],"outboundTag":"direct"}`, Target: "direct"},
	} {
		if _, err := s.AddRouting(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}

	block := "block"
	if _, err := s.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: "r", Target: &block}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "a.test"); got != "block" {
		t.Fatalf("after alter a.test -> %s", got)
	}
}

func TestFallbackNeedsSelection(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	on(t, s)

	if _, err := s.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_PROXY}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("proxy fallback with nothing selected: %v", err)
	}
	sub, ids := addSub(t, s, "Main")
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: ids["Main"]}); err != nil {
		t.Fatal(err)
	}
	// Proxy is the default, so selecting a config immediately routes unruled
	// traffic through it.
	if got := route(t, s, "anything.test"); got != "proxy" {
		t.Fatalf("default proxy fallback after selecting -> %s", got)
	}
	if _, err := s.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_DIRECT}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "anything.test"); got != "direct" {
		t.Fatalf("direct fallback -> %s", got)
	}
	if _, err := s.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_PROXY}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "anything.test"); got != "proxy" {
		t.Fatalf("proxy fallback -> %s", got)
	}
}

func TestPinnedConfigsAcrossSubscriptions(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	on(t, s)

	subA, idsA := addSub(t, s, "Main")
	subB, idsB := addSub(t, s, "Netflix")
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subA, ConfigId: idsA["Main"]}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_PROXY})

	target := "config:" + subB + "/" + idsB["Netflix"]
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "netflix", RuleJson: `{"domain":["full:netflix.test"]}`, Target: target}); err != nil {
		t.Fatal(err)
	}
	pinnedTag := "sub-" + subB + "-" + idsB["Netflix"]
	if got := route(t, s, "netflix.test"); got != pinnedTag {
		t.Fatalf("pinned rule -> %s, want %s", got, pinnedTag)
	}
	if got := route(t, s, "other.test"); got != "proxy" {
		t.Fatalf("unruled -> %s, want proxy", got)
	}

	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "x", RuleJson: `{"domain":["full:x.test"]}`, Target: "config:" + subB + "/nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("pinning a missing config: %v", err)
	}

	useSelected := pb.MissingServer_MISSING_SERVER_USE_SELECTED
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "relaxed", RuleJson: `{"domain":["full:relaxed.test"]}`, Target: target, WhenMissing: useSelected}); err != nil {
		t.Fatal(err)
	}
	// Removing the pinned config's subscription blocks a rule, unless it chose otherwise.
	if _, err := s.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: subB}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "netflix.test"); got != "block" {
		t.Fatalf("after removing its subscription, pinned rule -> %s, want block", got)
	}
	if got := route(t, s, "relaxed.test"); got != "proxy" {
		t.Fatalf("after removing its subscription, relaxed rule -> %s, want proxy", got)
	}
	rules, _ := s.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	if r := rules.Rules[0]; !r.FellBack || r.ResolvedOutboundTag != "block" || r.Target != target || r.TargetName != "Netflix" || r.WhenMissing != pb.MissingServer_MISSING_SERVER_BLOCK {
		t.Fatalf("rule = %v", r)
	}
	if r := rules.Rules[1]; !r.FellBack || r.ResolvedOutboundTag != "proxy" || r.WhenMissing != useSelected {
		t.Fatalf("relaxed rule = %v", r)
	}

	// Removing the selection's subscription keeps the proxy running from its copy.
	if _, err := s.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: subA}); err != nil {
		t.Fatal(err)
	}
	if got := route(t, s, "other.test"); got != "proxy" {
		t.Fatalf("selection lost with its subscription; unruled -> %s", got)
	}
	active, _ := s.GetActiveConfig(ctx, &pb.GetActiveConfigRequest{})
	if active.ConfigId != idsA["Main"] || active.Config != nil {
		t.Fatalf("active = %+v; want the id kept and config unset (stale)", active)
	}
}

func TestTunNeedsRoot(t *testing.T) {
	s := newTestServer(t)
	_, err := s.SetTunEnabled(context.Background(), &pb.SetTunEnabledRequest{Enabled: true})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("got %v, want FailedPrecondition", err)
	}
	var reason string
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.Domain == "masir" {
			reason = info.Reason
		}
	}
	if reason != "ROOT_REQUIRED" {
		t.Fatalf("details = %v, want ErrorInfo ROOT_REQUIRED", st.Details())
	}
	if s.state.Settings.Tun {
		t.Fatal("tun must not be saved without root")
	}
	if _, err := s.SetTunEnabled(context.Background(), &pb.SetTunEnabledRequest{Enabled: false}); err != nil {
		t.Fatalf("turning tun off needs no root: %v", err)
	}
}

func TestProbeKnowsTheRunningTun(t *testing.T) {
	s := &Server{xray: xray.New("")}
	if got := s.probeTunName(); got != "" {
		t.Errorf("without a TUN: %q", got)
	}
	s.running = running{proxy: true, tun: true, tunName: "utun42"}
	if got := s.probeTunName(); got != "utun42" {
		t.Errorf("with a TUN: %q", got)
	}
	s.state.Settings.DNSServers = []string{"192.0.2.53"}
	if got := s.probeDNS(); !slices.Equal(got, []string{"192.0.2.53"}) {
		t.Errorf("DNS servers: %v", got)
	}
}

// The interface number must survive an apply: Xray can't rename a TUN, so a new name
// would tear the interface (and every connection through it) down and back up.
func TestTunNameIsKeptWhileTheTunRuns(t *testing.T) {
	s := newTestServer(t)
	s.running = running{tun: true, tunName: "utun42"}
	if got := s.tunName(); got != "utun42" {
		t.Errorf("tunName while running = %q, want the one already in use", got)
	}

	s.running = running{}
	got := s.tunName()
	want := map[string]string{"darwin": `^utun\d+$`, "linux": `^utun\d+$`, "freebsd": `^masir\d+$`}[runtime.GOOS]
	if want == "" {
		want = `^$` // Xray picks
	}
	if !regexp.MustCompile(want).MatchString(got) {
		t.Errorf("tunName = %q, want a free name like %s", got, want)
	}
}

func TestBootRestoresSavedState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData")) // Windows reads its config dir from here
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir, err := paths.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	st := store.State{Settings: store.DefaultSettings()}
	st.Settings.Power = true
	st.Settings.AllowLAN = false
	st.Settings.ProxyPort = freePort(t)
	if err := store.Save(dir, st); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	xc := xray.New("")
	defer xc.Close()
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	boot(ctx, t, s, dir)
	if !xc.Running() || !listening(uint32(st.Settings.ProxyPort)) {
		t.Fatal("boot should bring up xray from the saved power setting")
	}
	if _, err := os.Stat(filepath.Join(dir, "xray.json")); err != nil {
		t.Fatalf("xray.json output: %v", err)
	}
	if _, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{}); err != nil {
		t.Fatalf("subscriptions after boot: %v", err)
	}
}

func TestFailedChangeLeavesStateAlone(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	on(t, s)

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	in := fmt.Sprintf(`{"protocol":"socks","listen":"127.0.0.1","port":%d}`, busy.Addr().(*net.TCPAddr).Port)
	if _, err := s.AddInbound(ctx, &pb.AddInboundRequest{Tag: "clash", InboundJson: in}); err == nil {
		t.Fatal("expected a busy port to fail")
	}
	if len(s.state.Inbounds) != 0 {
		t.Fatal("failed change reached memory")
	}
	saved, _ := store.Load(s.dir)
	if len(saved.Inbounds) != 0 {
		t.Fatal("failed change reached disk")
	}
	if !s.xray.Running() {
		t.Fatal("xray should still run the previous config")
	}
}

func TestIdleBootWaitsForPower(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData")) // Windows reads its config dir from here
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir, err := paths.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	st := store.State{Settings: store.DefaultSettings()}
	st.Settings.Power = true // left on by the last daemon
	st.Settings.AlwaysOnProxy = true
	st.Settings.AllowLAN = false
	st.Settings.ProxyPort = freePort(t)
	if err := store.Save(dir, st); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	xc := xray.New("")
	defer xc.Close()
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	s.StartIdle()
	boot(ctx, t, s, dir)
	if xc.Running() || listening(uint32(st.Settings.ProxyPort)) {
		t.Fatal("an idle daemon must not start xray, even with power and always-on proxy saved on")
	}
	// The saved choice stays on: an idle daemon (started by a short CLI command) must
	// not turn masir off for the next normal daemon. Its status still says off.
	if saved, _ := store.Load(dir); !saved.Settings.Power {
		t.Error("an idle start turned the saved power off")
	}
	if s.status().GetSettings().GetPower() {
		t.Error("an idle status claims masir is on while Xray is down")
	}

	// Other work doesn't wake it: rules change, xray stays down.
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "x", RuleJson: `{"domain":["full:x.com"]}`, Target: "direct"}); err != nil {
		t.Fatal(err)
	}
	if xc.Running() {
		t.Fatal("managing rules must not start xray on an idle daemon")
	}

	if _, err := s.SetPower(ctx, &pb.SetPowerRequest{On: true}); err != nil {
		t.Fatal(err)
	}
	if !xc.Running() || !listening(uint32(st.Settings.ProxyPort)) || s.Idle() {
		t.Fatal("turning masir on ends idle and starts xray")
	}
}

func TestIdleEndsWhenAlwaysOnProxyIsSwitchedOn(t *testing.T) {
	s := newTestServer(t)
	s.StartIdle()
	port := uint32(freePort(t))
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{ProxyPort: &port}); err != nil {
		t.Fatal(err)
	}
	if s.xray.Running() {
		t.Fatal("still idle after an unrelated setting")
	}
	on := true
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{AlwaysOnProxy: &on}); err != nil {
		t.Fatal(err)
	}
	if !s.xray.Running() || !listening(port) || s.Idle() {
		t.Fatal("switching always-on proxy on brings the proxy up")
	}
}

func TestListSubscriptionsIncludeConfigs(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	subID, _ := addSub(t, s, "alpha", "beta")

	resWithout, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: false})
	if err != nil {
		t.Fatal(err)
	}
	if len(resWithout.Subscriptions) == 0 {
		t.Fatal("expected at least one subscription")
	}
	for _, sub := range resWithout.Subscriptions {
		if sub.Id == subID && len(sub.Configs) != 0 {
			t.Fatalf("expected 0 configs without IncludeConfigs, got %d", len(sub.Configs))
		}
	}

	resWith, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	if err != nil {
		t.Fatal(err)
	}
	var found *pb.Subscription
	for _, sub := range resWith.Subscriptions {
		if sub.Id == subID {
			found = sub
			break
		}
	}
	if found == nil {
		t.Fatalf("subscription %s not found in list", subID)
	}
	if len(found.Configs) != 2 {
		t.Fatalf("expected 2 configs with IncludeConfigs, got %d", len(found.Configs))
	}
}

func TestRoutingDistinguishesUserRuleFromDefault(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	ctx := context.Background()
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "example", RuleJson: `{"domain":["full:example.test"]}`, Target: "direct"}); err != nil {
		t.Fatal(err)
	}
	for domain, want := range map[string]bool{"example.test": true, "other.test": false} {
		r, err := s.TestRouting(ctx, &pb.TestRoutingRequest{Domain: domain, Port: 443})
		if err != nil || !r.Matched || r.MatchedUserRule != want {
			t.Fatalf("%s: %v, %v", domain, r, err)
		}
	}
}

// A server saved by a version that accepted it isn't validated again when it is read, and
// this one makes Xray panic on the first connection. Selecting it must fail and keep the
// one that runs; a daemon that finds it selected must start.
func TestASavedServerThatXrayCannotRunIsRefused(t *testing.T) {
	s := newTestServer(t)
	subID, cfgs := addSub(t, s, "Main", "Other")
	ctx := context.Background()
	selectConfig := func(s *Server, name string) error {
		_, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs[name]})
		return err
	}
	if err := selectConfig(s, "Main"); err != nil {
		t.Fatal(err)
	}
	on(t, s)

	file := filepath.Join(s.dir, "subscriptions", subID+".json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var saved subs.Subscription
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	for i, c := range saved.Configs {
		if c.Name == "Other" {
			saved.Configs[i].Outbound = json.RawMessage(`{"protocol":"vless","settings":{"address":"127.0.0.1","port":9,"id":"b831381d-6324-4d53-ad4f-8cda48b30811","encryption":"none"},"streamSettings":{"network":"xhttp","xhttpSettings":{"mode":"packet-up","downloadSettings":{"network":"xhttp"}}}}`)
		}
	}
	if raw, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s.subs, err = subs.NewManager(filepath.Join(s.dir, "subscriptions"), filepath.Join(s.dir, "active.json"), nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := selectConfig(s, "Other"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("selecting the bad server = %v, want FailedPrecondition", err)
	}
	if a, err := s.subs.Active(); err != nil || a.ConfigID != cfgs["Main"] {
		t.Fatalf("selection = %+v, %v; want Main", a, err)
	}
	if st := statusOf(t, s); !st.ProxyRunning || st.LastError != "" {
		t.Fatalf("the previous server stopped: %+v", st)
	}

	// The same server already selected, as an older daemon leaves it.
	bad, err := s.subs.Config(subID, cfgs["Other"])
	if err != nil {
		t.Fatal(err)
	}
	if err := s.subs.SetActive(bad.Active(subID)); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	if err := s.xray.Close(); err != nil {
		t.Fatal(err)
	}
	next := New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	boot(ctx, t, next, s.dir)
	if st := statusOf(t, next); st.ProxyRunning || !strings.Contains(st.LastError, "downloadSettings") {
		t.Fatalf("status after boot = %+v, want the reason", st)
	}
	if _, err := next.SetPower(ctx, &pb.SetPowerRequest{On: false}); err != nil {
		t.Fatalf("turning masir off: %v", err)
	}
	if err := selectConfig(next, "Main"); err != nil {
		t.Fatal(err)
	}
	on(t, next)
}
