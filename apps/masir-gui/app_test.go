package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// fakeDaemon answers the calls the app makes, from a status and lists the test sets.
type fakeDaemon struct {
	pb.DaemonServiceClient // anything else panics: the test must not need it

	mu                                   sync.Mutex
	siteIcon                             func(site string) (*pb.GetSiteIconResponse, error)
	status                               *pb.Status
	subs                                 []*pb.Subscription
	failedSubs                           []string
	omitsFailedReport                    bool
	configs                              map[string][]*pb.SubscriptionConfig
	rules                                []*pb.RoutingRule
	calls                                []string
	failPow                              error
	failFallback, failRemove, failEnable error
	failSelect                           error
	failAdd, failSettings                error
	release                              *pb.ReleaseInfo
	releaseErr, startUpdateErr           error
	updateJob                            *pb.UpdateJob
	updateStream                         *fakeUpdateStream
	sourceConfigJSON                     string
	xrayConfig                           string
	restartVersion                       string
	checkAge                             time.Duration // the last check's max age
	legacyUpdateChannel                  bool
	failLists, failRules                 error
	listCalls                            int // how often the subscriptions were fetched
}

func (f *fakeDaemon) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

// count reports how many calls like s arrived.
func (f *fakeDaemon) count(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == s {
			n++
		}
	}
	return n
}

// ageAsked is the max age the last release check asked for.
func (f *fakeDaemon) ageAsked() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkAge
}

func (f *fakeDaemon) called(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == s {
			return true
		}
	}
	return false
}

func (f *fakeDaemon) ListSubscriptions(_ context.Context, r *pb.ListSubscriptionsRequest, _ ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	f.mu.Lock()
	f.listCalls++
	f.mu.Unlock()
	if f.failLists != nil {
		return nil, f.failLists
	}
	subs := make([]*pb.Subscription, len(f.subs))
	for i, s := range f.subs {
		cp := proto.Clone(s).(*pb.Subscription)
		if r != nil && r.IncludeConfigs {
			cp.Configs = f.configs[s.Id]
		}
		subs[i] = cp
	}
	return &pb.ListSubscriptionsResponse{Subscriptions: subs, FailedSubscriptionIds: f.failedSubs, ReportsFailedSubscriptions: !f.omitsFailedReport}, nil
}
func (f *fakeDaemon) GetSubscription(_ context.Context, r *pb.GetSubscriptionRequest, _ ...grpc.CallOption) (*pb.GetSubscriptionResponse, error) {
	return &pb.GetSubscriptionResponse{Configs: f.configs[r.Id]}, nil
}
func (f *fakeDaemon) AddSubscription(_ context.Context, r *pb.AddSubscriptionRequest, _ ...grpc.CallOption) (*pb.AddSubscriptionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "add "+r.Url)
	if f.failAdd != nil {
		return nil, f.failAdd
	}
	id := fmt.Sprintf("s%d", len(f.subs)+1)
	name := r.Name
	if name == "" {
		name = "imported"
	}
	sub := &pb.Subscription{
		Id:                          id,
		Name:                        name,
		Url:                         r.Url,
		CustomUpdateIntervalMinutes: r.CustomUpdateIntervalMinutes,
	}
	f.subs = append(f.subs, sub)
	return &pb.AddSubscriptionResponse{Subscription: sub}, nil
}
func (f *fakeDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{Rules: f.rules}, f.failRules
}

func (f *fakeDaemon) ListGeoCategories(context.Context, *pb.ListGeoCategoriesRequest, ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	return &pb.ListGeoCategoriesResponse{}, nil
}
func (f *fakeDaemon) SetPower(_ context.Context, r *pb.SetPowerRequest, _ ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	if r.On {
		f.log("power on")
	} else {
		f.log("power off")
	}
	return &pb.SetPowerResponse{}, f.failPow
}
func (f *fakeDaemon) SetTunEnabled(_ context.Context, r *pb.SetTunEnabledRequest, _ ...grpc.CallOption) (*pb.SetTunEnabledResponse, error) {
	f.log("tun")
	return &pb.SetTunEnabledResponse{}, nil
}
func (f *fakeDaemon) SetFallback(_ context.Context, r *pb.SetFallbackRequest, _ ...grpc.CallOption) (*pb.SetFallbackResponse, error) {
	f.log("fallback " + r.Fallback.String())
	return &pb.SetFallbackResponse{}, f.failFallback
}
func (f *fakeDaemon) SelectConfig(_ context.Context, r *pb.SelectConfigRequest, _ ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	f.log("select " + r.SubscriptionId + "/" + r.ConfigId)
	return &pb.SelectConfigResponse{}, f.failSelect
}
func (f *fakeDaemon) UpdateSettings(_ context.Context, r *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	f.mu.Lock()
	failErr := f.failSettings
	f.mu.Unlock()
	if failErr != nil {
		return nil, failErr
	}
	if r.RulesEnabled != nil {
		f.log("rules enabled " + map[bool]string{true: "on", false: "off"}[*r.RulesEnabled])
	}
	if r.AlwaysOnProxy != nil {
		f.log("always on " + map[bool]string{true: "on", false: "off"}[*r.AlwaysOnProxy])
	}
	if r.AllowLan != nil {
		f.log("lan " + map[bool]string{true: "on", false: "off"}[*r.AllowLan])
	}
	if r.ProxyPort != nil {
		f.log("port " + strconv.Itoa(int(*r.ProxyPort)))
	}
	if r.DohDns != nil {
		f.log("doh " + *r.DohDns)
	}
	if r.DnsServers != nil {
		f.log("dns " + strings.Join(r.DnsServers.Values, ","))
	}
	if r.TunDns != nil {
		f.log("tun dns " + strings.Join(r.TunDns.Values, ","))
	}
	if r.TunGateway != nil {
		f.log("gateway " + *r.TunGateway)
	}
	if r.SubIntervalMinutes != nil {
		f.log("interval " + strconv.Itoa(int(*r.SubIntervalMinutes)))
	}
	if r.XrayLogLevel != nil {
		f.log("log level " + *r.XrayLogLevel)
	}
	if r.Analytics != nil {
		f.log("analytics " + map[bool]string{true: "on", false: "off"}[*r.Analytics])
		f.mu.Lock()
		if f.status != nil && f.status.Settings != nil {
			f.status.Settings.Analytics = *r.Analytics
		}
		f.mu.Unlock()
	}
	if r.UpdateChannel != nil {
		f.log("update channel " + updateChannelString(*r.UpdateChannel))
		f.mu.Lock()
		if !f.legacyUpdateChannel && f.status != nil && f.status.Settings != nil {
			f.status.Settings.UpdateChannel = *r.UpdateChannel
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	var respSettings *pb.Settings
	if f.status != nil && f.status.Settings != nil {
		respSettings = proto.Clone(f.status.Settings).(*pb.Settings)
		if f.legacyUpdateChannel {
			respSettings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED
		} else if respSettings.UpdateChannel == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
			respSettings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_STABLE
		}
	}
	f.mu.Unlock()
	return &pb.UpdateSettingsResponse{Settings: respSettings}, nil
}

func (f *fakeDaemon) GetXrayConfig(context.Context, *pb.GetXrayConfigRequest, ...grpc.CallOption) (*pb.GetXrayConfigResponse, error) {
	f.log("get config")
	return &pb.GetXrayConfigResponse{Json: f.xrayConfig}, nil
}

func (f *fakeDaemon) GetSettings(context.Context, *pb.GetSettingsRequest, ...grpc.CallOption) (*pb.GetSettingsResponse, error) {
	return &pb.GetSettingsResponse{Settings: f.status.Settings, Defaults: &pb.Settings{
		Fallback:           pb.Fallback_FALLBACK_PROXY,
		ProxyPort:          7890,
		DohDns:             "https://1.1.1.1/dns-query",
		DnsServers:         []string{"1.1.1.1", "8.8.8.8"},
		TunGateway:         "10.10.20.1/24",
		SubIntervalMinutes: 12 * 60,
		XrayLogLevel:       "warning",
		Analytics:          true,
		RulesEnabled:       true,
	}}, nil
}
func (f *fakeDaemon) SetRuleEnabled(_ context.Context, r *pb.SetRuleEnabledRequest, _ ...grpc.CallOption) (*pb.SetRuleEnabledResponse, error) {
	f.log("rule " + r.RuleTags[0] + map[bool]string{true: " on", false: " off"}[r.Enabled])
	return &pb.SetRuleEnabledResponse{}, f.failEnable
}

func (f *fakeDaemon) RemoveRouting(_ context.Context, r *pb.RemoveRoutingRequest, _ ...grpc.CallOption) (*pb.RemoveRoutingResponse, error) {
	f.log("remove " + r.RuleTag)
	return &pb.RemoveRoutingResponse{}, f.failRemove
}

func (f *fakeDaemon) CheckUpdate(_ context.Context, r *pb.CheckUpdateRequest, _ ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	f.mu.Lock()
	f.checkAge = time.Duration(r.GetMaxAgeMs()) * time.Millisecond
	f.mu.Unlock()
	if r.GetForce() {
		f.log("check update force")
	} else {
		f.log("check update")
	}
	return &pb.CheckUpdateResponse{Release: f.release}, f.releaseErr
}

func (f *fakeDaemon) IgnoreUpdate(_ context.Context, r *pb.IgnoreUpdateRequest, _ ...grpc.CallOption) (*pb.IgnoreUpdateResponse, error) {
	f.log("ignore " + r.Version)
	f.log("ignore channel " + updateChannelString(r.Channel))
	if f.release == nil {
		return nil, nil
	}
	rel := proto.Clone(f.release).(*pb.ReleaseInfo)
	rel.IgnoredVersion = r.Version
	f.release = rel
	return &pb.IgnoreUpdateResponse{Release: f.release}, nil
}

func (f *fakeDaemon) GetSiteIcon(_ context.Context, r *pb.GetSiteIconRequest, _ ...grpc.CallOption) (*pb.GetSiteIconResponse, error) {
	if f.siteIcon == nil {
		return nil, status.Error(codes.Unimplemented, "an older daemon")
	}
	f.log("icon " + r.Site)
	return f.siteIcon(r.Site)
}

func (f *fakeDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: f.status}, nil
}

// StreamLogs is an empty log history.
func (f *fakeDaemon) StreamLogs(context.Context, *pb.StreamLogsRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pb.StreamLogsResponse], error) {
	return fakeLogStream{}, nil
}

type fakeLogStream struct{ grpc.ClientStream }

func (fakeLogStream) Recv() (*pb.StreamLogsResponse, error) { return nil, io.EOF }

func (f *fakeDaemon) Restart(context.Context, *pb.RestartRequest, ...grpc.CallOption) (*pb.RestartResponse, error) {
	f.log("restart")
	if f.restartVersion != "" {
		f.status.Version = f.restartVersion
	}
	return &pb.RestartResponse{}, nil
}

func (f *fakeDaemon) Shutdown(context.Context, *pb.ShutdownRequest, ...grpc.CallOption) (*pb.ShutdownResponse, error) {
	f.log("shutdown")
	return &pb.ShutdownResponse{}, nil
}

func (f *fakeDaemon) StartUpdate(context.Context, *pb.StartUpdateRequest, ...grpc.CallOption) (*pb.StartUpdateResponse, error) {
	f.log("start update")
	if f.startUpdateErr != nil {
		return &pb.StartUpdateResponse{Job: f.updateJob}, f.startUpdateErr
	}
	return &pb.StartUpdateResponse{Job: f.updateJob}, f.releaseErr
}

func (f *fakeDaemon) WatchUpdate(context.Context, *pb.WatchUpdateRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pb.WatchUpdateResponse], error) {
	f.log("watch update")
	return f.updateStream, nil
}

func (f *fakeDaemon) PauseUpdate(context.Context, *pb.PauseUpdateRequest, ...grpc.CallOption) (*pb.PauseUpdateResponse, error) {
	f.log("pause update")
	return &pb.PauseUpdateResponse{Job: f.updateJob}, nil
}

func (f *fakeDaemon) ResumeUpdate(context.Context, *pb.ResumeUpdateRequest, ...grpc.CallOption) (*pb.ResumeUpdateResponse, error) {
	f.log("resume update")
	return &pb.ResumeUpdateResponse{Job: f.updateJob}, nil
}

func (f *fakeDaemon) StopUpdate(context.Context, *pb.StopUpdateRequest, ...grpc.CallOption) (*pb.StopUpdateResponse, error) {
	f.log("stop update")
	return &pb.StopUpdateResponse{Job: f.updateJob}, nil
}

// fakeUpdateStream is a WatchUpdate stream that sends its jobs and then ends.
type fakeUpdateStream struct {
	jobs []*pb.UpdateJob
	at   int
	err  error
}

func (s *fakeUpdateStream) Recv() (*pb.WatchUpdateResponse, error) {
	if s.at >= len(s.jobs) {
		if s.err != nil {
			return nil, s.err
		}
		return nil, io.EOF
	}
	job := s.jobs[s.at]
	s.at++
	return &pb.WatchUpdateResponse{Job: job}, nil
}
func (s *fakeUpdateStream) Header() (metadata.MD, error) { return nil, nil }
func (s *fakeUpdateStream) Trailer() metadata.MD         { return nil }
func (s *fakeUpdateStream) CloseSend() error             { return nil }
func (s *fakeUpdateStream) Context() context.Context     { return context.Background() }
func (s *fakeUpdateStream) SendMsg(any) error            { return nil }
func (s *fakeUpdateStream) RecvMsg(any) error            { return nil }

func ukServers() *fakeDaemon {
	return &fakeDaemon{
		status: &pb.Status{
			Version: "0.1.0", Privileged: true, Revision: 1, TunAvailable: true,
			Settings:             &pb.Settings{Fallback: pb.Fallback_FALLBACK_PROXY, RulesEnabled: true, ProxyPort: 7890},
			ActiveSubscriptionId: "s1", ActiveConfigId: "c1", ActiveConfigName: "🇬🇧 England",
		},
		subs: []*pb.Subscription{{Id: "s1", Name: "marzban", ConfigCount: 2}},
		configs: map[string][]*pb.SubscriptionConfig{"s1": {
			{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", Latency: &pb.LatencyResult{LatencyMs: 2048, TestedAtMs: 1}},
			{Id: "c2", Name: "🇩🇪 Deutschland", Protocol: "trojan", Latency: &pb.LatencyResult{LatencyMs: 80, TestedAtMs: 1}},
		}},
		rules: []*pb.RoutingRule{
			{RuleTag: "r1", RuleJson: `{"domain":["geosite:google","full:a.test"]}`, Target: "proxy"},
			{RuleTag: "r2", RuleJson: `{"domain":["full:bank.test"]}`, Target: "direct", Disabled: true},
			{RuleTag: "r3", RuleJson: `{"process":["/Applications/Spotify.app/"]}`, Target: "proxy"},
		},
		updateStream: &fakeUpdateStream{},
	}
}

// hasNotice reports whether a notice with exactly this text is waiting or showing.
func hasNotice(a *app, message string) bool {
	for _, notice := range a.notices {
		if notice == message {
			return true
		}
	}
	return false
}

// newTestApp is an app on a fake daemon, with everything inline.
func newTestApp(f *fakeDaemon) *app {
	openAtLogin = func() bool { return false } // there is no running app to ask
	setOpenAtLogin = func(bool) error { return nil }
	quit = func() {}
	confirmPreparedUpdates = func() bool { return false } // confirmation tests opt in; other update mocks install immediately
	readClipboard = func() string { return "" }
	writeClipboard = func(string) {}
	showTrayNotification = func(string) {} // tests never call the real main-loop notification API
	readService = func() service.Info { return service.Info{} }
	serviceDefined = func() bool { return false }
	daemonAlive = func() bool { return true }           // the fake daemon answers
	startRootDaemon = func(string) error { return nil } // no password dialog in a test
	startServiceNow = func(string) error { return nil }
	markNoticeShown = func() {} // the test must not write the user's real config directory
	noticeShown = func() bool { return false }
	openURL = func(string) error { return nil }
	nowTime = time.Now
	troubleshootChecks = func() []doctor.Check { return fakeChecks(nil) } // never the machine the tests run on
	troubleshootConfigDir = func() (string, error) { return "", errors.New("no settings in a test") }
	namesResolve = func(context.Context) bool { return true } // no lookups from a test
	powerSlowAfter = func(time.Duration, func()) {}           // a slow toggle is a test of its own
	setAppPrereleases = func(bool) {}
	a := newApp(f, "")
	a.onboardingDone = true
	a.motion.instant = true
	a.refreshUI() // no waiting for animations
	a.refreshUI()
	a.async = func(fn func()) { fn() }
	a.refreshUI()
	a.version = "0.1.0"
	a.refreshUI()
	a.applyStatus(f.status)
	return a
}

func tester(a *app) *ui.Tester {
	tt := newTestUI(a.view, panelWidth, 900)
	tt.Frame()
	tt.Frame()
	return tt
}

func TestRefreshListsIgnoresOlderCompletion(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var completions []func()
	a.post = func(fn func()) { completions = append(completions, fn) }
	a.refreshUI()

	a.refreshLists()
	f.subs = append(f.subs, &pb.Subscription{Id: "s2", Name: "New subscription"})
	a.refreshLists()

	completions[1]()
	completions[0]()
	if subs := a.subscriptions.subscriptions; len(subs) != 2 || subs[1].Id != "s2" {
		t.Fatalf("subscription list reverted to an older result: %v", subs)
	}
}

// A list that couldn't be fetched is not an empty one: the page says so, offers another
// try, and still lets the person connect.
func TestAFailedServerListIsNotAnEmptyOne(t *testing.T) {
	f := ukServers()
	f.failLists = errFake
	a := newTestApp(f)
	var height float32
	a.onHeight = func(h float32) { height = h }
	tt := tester(a)
	settled := func(what string) {
		t.Helper()
		tt.Advance(time.Second)
		if footer, ok := tt.Find("Masir v0.1.0"); !ok || abs32(height-a.mainHeight) > 0.5 || height < footer.Y+footer.H {
			t.Fatalf("%s: window %.1f, content %.1f", what, height, a.mainHeight)
		}
	}
	if tt.HasText("No Servers Yet") || !tt.HasText("Couldn't load your servers") {
		t.Fatalf("after a failure: %q", tt.Texts())
	}
	settled("failed")
	if err := tt.Click("Connect"); err != nil || !f.called("power on") {
		t.Fatalf("the unloaded list keeps the switch off: %v, %v", err, f.calls)
	}

	release := held(a)
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Try Again"); err == nil && a.listRefresh != 2 {
		t.Fatal("a second try started beside the first")
	}
	f.failLists = nil
	release()
	tt.Frame()
	if tt.HasText("Couldn't load your servers") || !tt.HasText(ltr("United Kingdom")) {
		t.Fatalf("after a retry: %q", tt.Texts())
	}
	settled("loaded")

	// A later failure keeps what is on screen.
	f.failLists = errFake
	a.refreshLists()
	tt.Frame()
	if tt.HasText("Couldn't load your servers") || !tt.HasText(ltr("United Kingdom")) {
		t.Fatalf("a later failure hid the servers: %q", tt.Texts())
	}
}

// Until the first list arrives nobody knows whether there are servers.
func TestServersAreNotCalledMissingWhileTheyLoad(t *testing.T) {
	for _, name := range []string{"some", "none"} {
		t.Run(name, func(t *testing.T) {
			f := ukServers()
			if name == "none" {
				f.subs, f.configs = nil, nil
				f.status.ActiveSubscriptionId, f.status.ActiveConfigId = "", ""
			}
			a := newTestApp(f)
			a.listsLoaded = false
			a.subscriptions = subscriptionStore{}
			release := held(a)
			a.refreshLists()
			tt := tester(a)
			if tt.HasText("No Servers Yet") || !tt.HasText("Tunnel") {
				t.Fatalf("while loading: %q", tt.Texts())
			}
			loading := a.mainHeight
			release()
			tt.Advance(time.Second)
			if got := tt.HasText("No Servers Yet"); got != (name == "none") {
				t.Fatalf("once loaded: %q", tt.Texts())
			}
			if name == "some" && abs32(a.mainHeight-loading) > 0.5 {
				t.Fatalf("the panel went from %.1f to %.1f as the servers arrived", loading, a.mainHeight)
			}
		})
	}
}

// The places that list servers wait for them too, instead of saying there are none.
func TestAnUnloadedServerListIsNotAnEmptyOne(t *testing.T) {
	const waiting = "Waiting for available servers"
	loading := func(servers bool) (*app, func()) {
		f := ukServers()
		if !servers {
			f.subs, f.configs = nil, nil
		}
		f.status.ActiveSubscriptionId, f.status.ActiveConfigId = "", ""
		a := newTestApp(f)
		a.listsLoaded = false
		a.subscriptions = subscriptionStore{}
		a.serverRowsRev++
		release := held(a)
		a.refreshLists()
		return a, release
	}
	t.Run("server list", func(t *testing.T) {
		a, release := loading(true)
		tt := tester(a)
		a.toggle(sectionServers)
		a.refreshUI()
		tt.Advance(time.Second)
		if tt.HasText("No matching servers") || !tt.HasText(waiting) {
			t.Fatalf("while loading: %q", tt.Texts())
		}
		release()
		tt.Advance(time.Second)
		if tt.HasText(waiting) || !tt.HasText(ltr("Deutschland")) {
			t.Fatalf("once loaded: %q", tt.Texts())
		}
		a.query = "nothing like this"
		a.refreshUI()
		tt.Advance(time.Second)
		if !tt.HasText("No matching servers") {
			t.Fatalf("a search without a match: %q", tt.Texts())
		}
	})
	t.Run("rule destination", func(t *testing.T) {
		const hint = "Add a config to pin a specific server."
		for _, servers := range []bool{true, false} {
			a, release := loading(servers)
			a.newRule()
			a.toggleRuleAccordion("destination")
			tt := tester(a)
			tt.Advance(time.Second)
			if tt.HasText(hint) || !tt.HasText(waiting) {
				t.Fatalf("while loading: %q", tt.Texts())
			}
			release()
			tt.Advance(time.Second)
			if tt.HasText(waiting) || tt.HasText(hint) == servers {
				t.Fatalf("once loaded with servers=%v: %q", servers, tt.Texts())
			}
		}
	})
	t.Run("onboarding", func(t *testing.T) {
		for _, servers := range []bool{true, false} {
			a, release := loading(servers)
			a.onboardingDone, a.onboardingStep = false, onboardingStepCount-1
			a.resetForOpen()
			tt := newTestUI(a.view, panelWidth, onboardingHeight)
			tt.Advance(time.Second)
			if tt.HasText("Add Config") || !tt.HasText("Open Masir") || tt.HasText("Next, add your first subscription to start.") {
				t.Fatalf("while loading: %q", tt.Texts())
			}
			release()
			tt.Advance(time.Second)
			if tt.HasText("Add Config") == servers {
				t.Fatalf("once loaded with servers=%v: %q", servers, tt.Texts())
			}
		}
	})
}

// Rules that couldn't be fetched come with the next status, though its revision is the same.
func TestFailedRulesAreFetchedAgain(t *testing.T) {
	f := ukServers()
	f.failRules = errFake
	a := newTestApp(f)
	if len(a.rules.rules) != 0 || len(a.subscriptions.servers) != 2 {
		t.Fatalf("%d rules, %d servers", len(a.rules.rules), len(a.subscriptions.servers))
	}
	f.failRules = nil
	a.applyStatus(f.status)
	if len(a.rules.rules) != 3 {
		t.Fatalf("%d rules after the next status", len(a.rules.rules))
	}
}

// The daemon answers a change and announces it with a status, in either order. The lists
// are fetched once for both, after the change.
func TestAChangeFetchesTheListsOnce(t *testing.T) {
	for _, statusFirst := range []bool{false, true} {
		f := ukServers()
		a := newTestApp(f)
		before := f.listCalls
		release := held(a)
		a.setRuleEnabled("r2", true)
		changed := proto.Clone(f.status).(*pb.Status)
		changed.Revision++
		announce := func() {
			f.rules[1] = proto.Clone(f.rules[1]).(*pb.RoutingRule)
			f.rules[1].Disabled = false
			a.applyStatus(changed)
		}
		if statusFirst {
			announce()
		}
		release()
		if !statusFirst {
			announce()
			release()
		}
		if got := f.listCalls - before; got != 1 {
			t.Fatalf("status first %v: fetched the lists %d times", statusFirst, got)
		}
		if a.rules.rules[1].Disabled || a.ruleList()[1].Disabled {
			t.Fatalf("status first %v: the change is not in the list", statusFirst)
		}
	}
}

// A setting has nothing to do with the lists, so saving one fetches none by itself.
func TestSavingASettingFetchesNoLists(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	before := f.listCalls
	a.saveBootstrapDNS("9.9.9.9")
	a.portText = "8000"
	a.applyPort()
	a.setRulesEnabled(false)
	if !f.called("dns 9.9.9.9") || !f.called("port 8000") || !f.called("rules enabled off") {
		t.Fatalf("calls = %v", f.calls)
	}
	if f.listCalls != before {
		t.Fatalf("fetched the lists %d times", f.listCalls-before)
	}
}

// Another daemon can count to the same revision, and a change made while no status arrived
// was never announced: a connection that comes back fetches the lists whatever it says.
func TestTheListsAreFetchedAgainAfterTheDaemonWasGone(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.setUnreachable()
	f.rules = f.rules[:1]
	a.applyStatus(f.status)
	if len(a.rules.rules) != 1 {
		t.Fatalf("%d rules, want the daemon's one", len(a.rules.rules))
	}
}

func TestMainPanelShowsTheServerAndRules(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	for _, want := range []string{"Disconnected", "Ready to connect", "Tunnel", "Direct", "Traffic uses the tunnel unless a rule matches.", ltr("United Kingdom"), ltr("marzban • England"), "2,048", "ms", "RULES", "rules", "Masir v0.1.0"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
}

func TestPowerSwitchConnects(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := tester(a)
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	if !f.called("power on") || !f.called("tun") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestPowerSwitchIsOffWithoutServers(t *testing.T) {
	f := ukServers()
	f.subs, f.configs = nil, nil
	a := newTestApp(f)
	tt := tester(a)
	if !tt.HasText("No Servers Yet") {
		t.Fatalf("texts = %q", tt.Texts())
	}
	_ = tt.Click("Connect")
	if f.called("power on") {
		t.Fatal("connected with no server to connect to")
	}
}

func TestModeSwitchesFallback(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := tester(a)
	if err := tt.Click("Direct"); err != nil {
		t.Fatal(err)
	}
	if !f.called("fallback FALLBACK_DIRECT") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestPickingAServer(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := tester(a)
	_ = tt.Click(ltr("United Kingdom")) // opens the list
	tt.Advance(time.Second)             // it grows into view
	if a.open != sectionServers || !tt.HasText("Germany") {
		t.Fatalf("open = %v, texts = %q", a.open, tt.Texts())
	}
	if err := tt.Click(ltr("Germany")); err != nil {
		t.Fatal(err)
	}
	if !f.called("select s1/c2") || a.open != sectionNone {
		t.Fatalf("calls = %v, open = %v", f.calls, a.open)
	}
}

func TestRulesListAndSwitch(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := tester(a)
	_ = tt.Click("RULES")
	tt.Advance(time.Second)
	if _, ok := tt.Find(ltr("r1")); !ok {
		t.Fatalf("texts = %q", tt.Texts())
	}
	if _, ok := tt.Find(ltr("r2")); !ok {
		t.Fatalf("texts = %q", tt.Texts())
	}
	_ = tt.Click("Use rules")
	if !f.called("rules enabled off") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestFailedConnectIsToldToThePerson(t *testing.T) {
	f := ukServers()
	f.failPow = errFake
	a := newTestApp(f)
	tt := tester(a)
	_ = tt.Click("Connect")
	tt.Frame()
	if !(tt.HasText("Couldn't connect") && tt.HasText("Try again in a moment.")) { // the retained toast is visible
		t.Fatalf("notices left: %v", a.notices)
	}
	if a.busy != "" {
		t.Fatalf("still busy: %q", a.busy)
	}
}

func TestSettingsAndBack(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second) // the page slides in
	for _, want := range []string{"Settings", "Always-on Proxy Port", "Port Number", "Quit Masir"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("marzban") {
		t.Errorf("settings still lists subscriptions: %q", tt.Texts())
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("RULES") {
		t.Fatalf("not back on the main page: %q", tt.Texts())
	}
}

// TestAddSubscriptionReturnsToMain checks that the add form opened from the main page
// goes back there; settings no longer lists subscriptions.
func TestAddSubscriptionReturnsToMain(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	if err := tt.Click("Add Config"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("Add Config") {
		t.Fatalf("not on the add page: %q", tt.Texts())
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("RULES") {
		t.Fatalf("not back on the main page: %q", tt.Texts())
	}
}

func TestSpeedAndDurationFormats(t *testing.T) {
	for in, want := range map[uint64]string{0: "0KB/s", 1: "0.1KB/s", 300: "0.3KB/s", 1024: "1KB/s", 2048: "2KB/s", 3 << 20: "3.0MB/s", 50 << 20: "50MB/s"} {
		if got := speed(in); got != want {
			t.Errorf("speed(%d) = %q, want %q", in, got, want)
		}
	}
	if got := formatMs(2048); got != "2,048ms" {
		t.Errorf("formatMs = %q", got)
	}
}

func TestServerTitleUsesTheCountryOfTheFlag(t *testing.T) {
	flag, title, detail := serverTitle("🇬🇧 انگلیس")
	if flag != "🇬🇧" || title != "United Kingdom" || detail != "انگلیس" {
		t.Fatalf("got %q %q %q", flag, title, detail)
	}
	if _, title, detail := serverTitle("Frankfurt 1"); title != "Frankfurt 1" || detail != "" {
		t.Fatalf("got %q %q", title, detail)
	}
}

func TestServerSearchMatchesTheFlagCountry(t *testing.T) {
	a := newTestApp(ukServers())
	a.query = "Germany"
	a.refreshUI()
	got := a.filteredServers()
	if len(got) != 1 || got[0].key.cfg != "c2" {
		t.Fatalf("searching Germany found %+v", got)
	}
	a.query = "United Kingdom"
	a.refreshUI()
	if got := a.filteredServers(); len(got) != 1 || got[0].key.cfg != "c1" {
		t.Fatalf("searching United Kingdom found %+v", got)
	}
}

func TestClosingAListClearsItsSearch(t *testing.T) {
	a := newTestApp(ukServers())
	a.open, a.query = sectionServers, "Germany"
	a.refreshUI()
	a.toggle(sectionServers)
	if a.query != "" {
		t.Fatalf("the server search stayed: %q", a.query)
	}
	a.open, a.ruleQuery = sectionRules, "google"
	a.refreshUI()
	a.toggle(sectionRules)
	if a.ruleQuery != "" {
		t.Fatalf("the rules search stayed: %q", a.ruleQuery)
	}
}

func TestServerListKeepsItsHeightWhenSearching(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	if err := tt.Click(ltr("United Kingdom")); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	before, ok := tt.Find("RULES")
	if !ok {
		t.Fatalf("no rules header: %q", tt.Texts())
	}
	if a.serverListH <= 0 {
		t.Fatalf("the open list was not measured: %v", a.serverListH)
	}
	tt.Type("no-such-outbound")
	tt.Frame()
	after, ok := tt.Find("RULES")
	if !ok {
		t.Fatalf("no rules header after searching: %q", tt.Texts())
	}
	if d := before.Y - after.Y; d > 1 || d < -1 {
		t.Fatalf("the list changed height while searching: rules at %v then %v", before.Y, after.Y)
	}
}

func TestRulesListKeepsItsHeightWhenSearching(t *testing.T) {
	a, _, tt := openRules(t)
	if a.ruleListH <= 0 {
		t.Fatalf("the open rules list was not measured: %v", a.ruleListH)
	}
	before, ok := tt.Find("Masir v0.1.0")
	if !ok {
		t.Fatalf("no footer: %q", tt.Texts())
	}
	tt.Type("no-such-rule")
	tt.Frame()
	after, ok := tt.Find("Masir v0.1.0")
	if !ok {
		t.Fatalf("no footer after searching: %q", tt.Texts())
	}
	if d := before.Y - after.Y; d > 1 || d < -1 {
		t.Fatalf("the rules list changed height while searching: footer at %v then %v", before.Y, after.Y)
	}
}

func TestFlagOf(t *testing.T) {
	flag, rest := flagOf("🇬🇧 United Kingdom")
	if flag != "🇬🇧" || rest != "United Kingdom" {
		t.Fatalf("got %q %q", flag, rest)
	}
	if flag, rest := flagOf("Plain"); flag != "" || rest != "Plain" {
		t.Fatalf("got %q %q", flag, rest)
	}
}

type fakeError string

func (e fakeError) Error() string { return string(e) }

const errFake = fakeError("boom")

func TestRollingNumbersKeepTheirLabelAndRoll(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	if !tt.HasText("2,048") {
		t.Fatalf("the number isn't labelled: %q", tt.Texts())
	}
	// A new measurement: the digits that change roll, and then it reads the new number.
	k := serverKey{"s1", "c1"}
	a.latency[k] = 2075
	bump(a.uiLatency)
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	if !tt.FrameRequested() {
		t.Fatal("the digits don't roll: no frames are asked for")
	}
	tt.Advance(time.Second)
	if !tt.HasText("2,075") || tt.FrameRequested() {
		t.Fatalf("did not settle on the new number: %q", tt.Texts())
	}
}

func TestLatencyRollsFromTheOldNumberAfterATest(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	k := serverKey{"s1", "c1"}

	a.testing[k] = true
	bump(a.uiLatency) // a test starts: the old number stays
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("2,048") {
		t.Fatalf("the old number went away during the test: %q", tt.Texts())
	}

	delete(a.testing, k)
	a.latency[k] = 176
	bump(a.uiLatency) // and ends with a new one
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	if !tt.FrameRequested() {
		t.Fatal("the result didn't roll in: nothing is moving")
	}
	tt.Advance(time.Second)
	if !tt.HasText("176") || tt.FrameRequested() {
		t.Fatalf("did not settle on the result: %q", tt.Texts())
	}
}

// openRules opens the rules list and lets it settle.
func openRules(t *testing.T) (*app, *fakeDaemon, *ui.Tester) {
	t.Helper()
	f := ukServers()
	a := newTestApp(f)
	tt := tester(a)
	if err := tt.Click("RULES"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	return a, f, tt
}

func TestSearchFieldsTakeTheKeyboardAsTheirListsOpen(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	_ = tt.Click(ltr("United Kingdom"))
	tt.Advance(time.Second)
	if !tt.Focused("Search servers…") {
		t.Fatal("the server search didn't get the keyboard")
	}
	_ = tt.Click(ltr("United Kingdom")) // closes it
	tt.Advance(time.Second)
	_ = tt.Click("RULES")
	tt.Advance(time.Second)
	if !tt.Focused("Search rules...") {
		t.Fatal("the rules search didn't get the keyboard")
	}
}

// An application rule that kept masir's suggested name is listed by the app's name,
// not by that generated name.
func TestApplicationRulesShowTheAppsName(t *testing.T) {
	f := ukServers()
	f.rules = []*pb.RoutingRule{{RuleTag: "spotify-app-proxy", RuleJson: `{"process":["/Applications/Spotify.app/"]}`, Target: "proxy"}}
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if !tt.HasText("Spotify") {
		t.Fatalf("texts = %q", tt.Texts())
	}
	if _, ok := tt.Find(ltr("spotify-app-proxy")); ok {
		t.Fatalf("the suggested name is shown as a title: %q", tt.Texts())
	}
}

func TestSwipingARowLeftShowsItsButtons(t *testing.T) {
	_, f, tt := openRules(t)
	if tt.HasText("Remove Rule") {
		t.Fatal("the buttons are showing on a closed row")
	}
	box, ok := tt.Find(ltr("r1"))
	if !ok {
		t.Fatalf("no row: %q", tt.Texts())
	}
	for i := 0; i < 6; i++ { // fingers moving left
		tt.Scroll(ui.Point{X: box.X + box.W/2, Y: box.Y + box.H/2}, -24, 0)
		tt.Advance(12 * time.Millisecond)
	}
	tt.Advance(time.Second)
	if err := tt.Click("Remove Rule"); err != nil {
		t.Fatalf("the buttons didn't come in: %v", err)
	}
	if f.called("remove r1") {
		t.Fatal("rule removed before confirmation")
	}
	tt.Advance(confirmGuard)
	if err := tt.Click("Remove"); err != nil {
		t.Fatal(err)
	}
	if !f.called("remove r1") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestRightClickOpensTheRuleMenu(t *testing.T) {
	a, f, tt := openRules(t)
	if err := tt.RightClick(ltr("r2")); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	for _, want := range []string{"Edit Rule", "Enable Rule", "Remove Rule"} { // r2 is disabled
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	if err := tt.Click("Remove Rule"); err != nil {
		t.Fatal(err)
	}
	if f.called("remove r2") {
		t.Fatal("rule removed before confirmation")
	}
	tt.Advance(confirmGuard)
	if err := tt.Click("Remove"); err != nil {
		t.Fatal(err)
	}
	if !f.called("remove r2") || a.menu.open {
		t.Fatalf("calls = %v, menu open = %v", f.calls, a.menu.open)
	}
}

func TestMenuClosesOnAPressOutsideIt(t *testing.T) {
	a, f, tt := openRules(t)
	_ = tt.RightClick(ltr("r2"))
	tt.Advance(time.Second)
	tt.ClickAt(ui.Point{X: 5, Y: 5})
	tt.Advance(time.Second)
	if a.menu.open || tt.HasText("Remove Rule") {
		t.Fatal("the menu stayed open")
	}
	if f.called("remove r2") {
		t.Fatal("the press outside chose something")
	}
}

// held makes the daemon's answers wait until the test lets them through, so what the screen
// shows in the meantime is what the person sees before the daemon has said anything.
func held(a *app) (release func()) {
	var queue []func()
	a.async = func(fn func()) { queue = append(queue, fn) }
	a.refreshUI()
	return func() {
		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]
			fn()
		}
	}
}

func TestModeChangeShowsBeforeTheDaemonAnswers(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	release := held(a)
	tt := tester(a)
	if err := tt.Click("Direct"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Traffic goes direct unless a rule matches.") {
		t.Fatalf("the change isn't showing: %q", tt.Texts())
	}
	if f.called("fallback FALLBACK_DIRECT") {
		t.Fatal("the daemon was asked before the screen changed")
	}
	release()
	tt.Frame()
	if !f.called("fallback FALLBACK_DIRECT") || !tt.HasText("Traffic goes direct unless a rule matches.") {
		t.Fatalf("calls = %v, texts = %q", f.calls, tt.Texts())
	}
}

func TestRefusedModeChangeGoesBackAndSaysWhy(t *testing.T) {
	f := ukServers()
	f.failFallback = errFake
	a := newTestApp(f)
	release := held(a)
	tt := tester(a)
	_ = tt.Click("Direct")
	if !tt.HasText("Traffic goes direct unless a rule matches.") {
		t.Fatal("the change isn't showing first")
	}
	release()
	tt.Frame()
	if !tt.HasText("Traffic uses the tunnel unless a rule matches.") || tt.HasText("Traffic goes direct unless a rule matches.") {
		t.Fatalf("it didn't go back: %q", tt.Texts())
	}
	if !(tt.HasText("Couldn't change the mode") && tt.HasText("Try again in a moment.")) { // the retained toast is visible
		t.Fatalf("the toast wasn't shown: %v", a.notices)
	}
}

func TestSelectingAServerShowsItAtOnce(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	release := held(a)
	tt := tester(a)
	_ = tt.Click(ltr("United Kingdom"))
	tt.Advance(time.Second)
	_ = tt.Click(ltr("Germany"))
	tt.Advance(time.Second)
	if !tt.HasText(ltr("Germany")) {
		t.Fatalf("the server row doesn't show the choice: %q", tt.Texts())
	}
	release()
}

func TestRuleSwitchedOffShowsAtOnceAndGoesBackIfRefused(t *testing.T) {
	f := ukServers()
	f.failEnable = errFake
	a := newTestApp(f)
	release := held(a)
	tt := tester(a)
	_ = tt.Click("RULES")
	tt.Advance(time.Second)
	_ = tt.RightClick(ltr("r1"))
	tt.Advance(time.Second)
	_ = tt.Click("Disable Rule")
	tt.Advance(time.Second)
	if r := a.ruleByTag("r1"); r != nil && r.Disabled {
		t.Fatal("the daemon's rule was changed")
	}
	if shown := a.ruleList(); !shownDisabled(shown, "r1") {
		t.Fatal("the rule doesn't show as off")
	}
	release()
	tt.Frame()
	if shownDisabled(a.ruleList(), "r1") {
		t.Fatal("it stayed off after the daemon refused")
	}
}

func shownDisabled(rules []*pb.RoutingRule, tag string) bool {
	for _, r := range rules {
		if r.RuleTag == tag {
			return r.Disabled
		}
	}
	return false
}

func TestRemovedRuleLeavesAtOnceAndReturnsIfRefused(t *testing.T) {
	f := ukServers()
	f.failRemove = errFake
	a := newTestApp(f)
	release := held(a)
	tt := tester(a)
	_ = tt.Click("RULES")
	tt.Advance(time.Second)
	_ = tt.RightClick(ltr("r2"))
	tt.Advance(time.Second)
	_ = tt.Click("Remove Rule")
	tt.Advance(confirmGuard)
	_ = tt.Click("Remove")
	tt.Advance(time.Second)
	if tt.HasText(ltr("r2")) || !tt.HasText("rules") {
		t.Fatalf("the rule is still listed: %q", tt.Texts())
	}
	release()
	tt.Frame()
	tt.Advance(time.Second)
	if !tt.HasText(ltr("r2")) {
		t.Fatalf("the rule didn't come back: %q", tt.Texts())
	}
}

// A login item left by an earlier copy can make register fail. The toggle clears it and
// registers again instead of just reporting "Couldn't change it".
func TestOpenAtLoginClearsAStaleRegistration(t *testing.T) {
	a := newTestApp(ukServers())
	calls := []bool{}
	old := setOpenAtLogin
	setOpenAtLogin = func(on bool) error {
		calls = append(calls, on)
		if len(calls) == 1 && on {
			return errors.New("mygo: already registered")
		}
		return nil
	}
	t.Cleanup(func() { setOpenAtLogin = old })

	a.setLoginEnabled(true)
	if !a.loginOn || !a.loginChecked || a.loginNeedsApproval {
		t.Fatalf("on=%v checked=%v approval=%v", a.loginOn, a.loginChecked, a.loginNeedsApproval)
	}
	if len(calls) != 3 || calls[0] != true || calls[1] != false || calls[2] != true {
		t.Fatalf("calls = %v, want [true false true]", calls)
	}
}

// When macOS still needs the person to allow the item, the Settings page explains it.
func TestOpenAtLoginShowsTheApprovalHint(t *testing.T) {
	a := newTestApp(ukServers())
	old := setOpenAtLogin
	setOpenAtLogin = func(bool) error {
		return errors.New("mygo: allow Masir to open at login in System Settings > General > Login Items")
	}
	t.Cleanup(func() { setOpenAtLogin = old })

	a.setLoginEnabled(true)
	if !a.loginNeedsApproval {
		t.Fatal("the approval state was not recorded")
	}
	if a.loginOn {
		t.Fatal("a failed registration left the switch on")
	}
}

func TestDescribe(t *testing.T) {
	// codes.Unavailable
	err := status.Error(codes.Unavailable, "connection error")
	if got := inlineHint(err, "retry"); got != "Masir lost contact with the background service. Try again in a moment." {
		t.Fatalf("inlineHint() = %q", got)
	}
	err = status.Error(codes.Unavailable, "fetch failed: connection refused")
	if got := inlineHint(err, "retry"); got != "Check your internet connection and try again." {
		t.Fatalf("inlineHint() = %q", got)
	}
	// codes.Unimplemented
	err = status.Error(codes.Unimplemented, "method not supported")
	if got := inlineHint(err, "retry"); got != "Update Masir to use this feature." {
		t.Fatalf("inlineHint() = %q", got)
	}
	// ROOT_REQUIRED
	st := status.New(codes.FailedPrecondition, "tun mode needs the daemon to run as root")
	withDetails, err := st.WithDetails(&errdetails.ErrorInfo{
		Domain: "masir",
		Reason: "ROOT_REQUIRED",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := client.ErrorReason(withDetails.Err()); got != "ROOT_REQUIRED" {
		t.Fatalf("ErrorReason() = %q", got)
	}
	if got := inlineHint(withDetails.Err(), "retry"); got != "Install the background service to use tunnel mode." {
		t.Fatalf("inlineHint() = %q", got)
	}
}

func TestDroppedDaemonShowsOneToastAndRollsBack(t *testing.T) {
	f := ukServers()
	f.failFallback = status.Error(codes.Unavailable, "connection error")
	f.failEnable = status.Error(codes.Unavailable, "connection error")
	a := newTestApp(f)
	release := held(a)
	_ = tester(a)

	a.setFallback(pb.Fallback_FALLBACK_DIRECT)
	a.setRuleEnabled("r1", false)

	if a.fallback() != pb.Fallback_FALLBACK_DIRECT {
		t.Fatal("fallback didn't change optimistically")
	}
	if !a.ruleList()[0].Disabled {
		t.Fatal("rule didn't disable optimistically")
	}

	release()

	if a.fallback() == pb.Fallback_FALLBACK_DIRECT {
		t.Fatal("fallback didn't roll back after daemon dropped")
	}
	if a.ruleList()[0].Disabled {
		t.Fatal("rule didn't roll back after daemon dropped")
	}

	if len(a.notices) != 1 {
		t.Fatalf("expected 1 toast on dropped daemon, got %d: %v", len(a.notices), a.notices)
	}
	if a.notices[0] != "Masir lost contact with the background service. Try again in a moment." {
		t.Fatalf("expected canonical notice 'can't reach the masir daemon', got %q", a.notices[0])
	}
}

func TestFailPreservesPrefixForNonConnectionErrors(t *testing.T) {
	a := newTestApp(ukServers())
	a.fail("Couldn't refresh that subscription: ", status.Error(codes.Unavailable, "fetch failed: bad status 500"))
	if len(a.notices) != 1 {
		t.Fatalf("expected 1 notice, got %d", len(a.notices))
	}
	want := "Couldn't refresh that subscription. The server is having trouble. Try again later."
	if a.notices[0] != want {
		t.Fatalf("notice = %q, want %q", a.notices[0], want)
	}
}

func (f *fakeDaemon) GetSubscriptionConfigJSON(_ context.Context, r *pb.GetSubscriptionConfigJSONRequest, _ ...grpc.CallOption) (*pb.GetSubscriptionConfigJSONResponse, error) {
	f.log("config json " + r.SubscriptionId + "/" + r.ConfigId)
	return &pb.GetSubscriptionConfigJSONResponse{Json: f.sourceConfigJSON}, nil
}

// Like the app root, component fixtures rebuild their palette at a theme boundary.
// Daemon deadlines in fixtures use wall time, so align the test clock with them.
func newTestUI(view func(), width, height float32) *ui.Tester {
	return ui.NewTesterWith(func() { c := ui.Current(); ui.DynamicOn(func() bool { return c.Theme().Dark }, func(bool) { view() }) }, width, height, ui.TesterOptions{Now: time.Now()})
}
