package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// setupDaemon keeps what the daemon keeps, and changes it the way the daemon does. calls
// lists the requests that change something; failOn makes one of them fail.
type setupDaemon struct {
	pb.DaemonServiceClient
	t         *testing.T
	providers map[string][]string // server names by subscription address
	settings  *pb.Settings
	subs      []*pb.Subscription
	own       []*pb.SubscriptionConfig
	ownJSON   map[string]string
	outbounds []*pb.TaggedConfig
	inbounds  []*pb.TaggedConfig
	rules     []*pb.RoutingRule
	active    string
	stale     string // the active server's name, once it is gone
	geoDir    string
	ids       int
	calls     []string
	failOn    string
	liveWhile []string // rules that were on while they matched traffic they shouldn't
}

func defaultSettings() *pb.Settings {
	return &pb.Settings{Fallback: pb.Fallback_FALLBACK_PROXY, ProxyPort: 7890, DohDns: "https://1.1.1.1/dns-query",
		DnsServers: []string{"1.1.1.1", "8.8.8.8"}, TunGateway: "10.10.20.1/24", SubIntervalMinutes: 720, XrayLogLevel: "warning",
		Analytics: true, RulesEnabled: true, UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_STABLE}
}

func newSetupDaemon(t *testing.T) *setupDaemon {
	return &setupDaemon{t: t, settings: defaultSettings(), ownJSON: map[string]string{}, geoDir: t.TempDir(), providers: map[string][]string{
		"https://one.example/token-1": {"Berlin", "Paris", "Berlin"},
		"https://two.example/token-2": {"Oslo", "Rome"},
	}}
}

func (d *setupDaemon) newID() string {
	d.ids++
	return fmt.Sprintf("%s-%d", filepath.Base(d.geoDir)+strings.ReplaceAll(d.t.Name(), "/", "-"), d.ids)
}

func (d *setupDaemon) did(call string) error {
	if d.failOn != "" && strings.HasPrefix(call, d.failOn) {
		return status.Error(codes.Internal, "it broke")
	}
	d.calls = append(d.calls, call)
	return nil
}

func (d *setupDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{Settings: d.settings, GeoDir: d.geoDir, ActiveConfigName: d.stale}}, nil
}
func (d *setupDaemon) GetSettings(context.Context, *pb.GetSettingsRequest, ...grpc.CallOption) (*pb.GetSettingsResponse, error) {
	return &pb.GetSettingsResponse{Settings: proto.Clone(d.settings).(*pb.Settings), Defaults: defaultSettings()}, nil
}
func (d *setupDaemon) UpdateSettings(_ context.Context, req *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	if err := d.did("settings"); err != nil {
		return nil, err
	}
	set := func(on *bool, to *bool) {
		if on != nil {
			*to = *on
		}
	}
	set(req.AllowLan, &d.settings.AllowLan)
	set(req.AlwaysOnProxy, &d.settings.AlwaysOnProxy)
	set(req.Analytics, &d.settings.Analytics)
	set(req.RulesEnabled, &d.settings.RulesEnabled)
	if req.ProxyPort != nil {
		d.settings.ProxyPort = *req.ProxyPort
	}
	if req.DohDns != nil {
		d.settings.DohDns = *req.DohDns
	}
	if req.DnsServers != nil {
		d.settings.DnsServers = req.DnsServers.Values
	}
	return &pb.UpdateSettingsResponse{Settings: d.settings}, nil
}
func (d *setupDaemon) SetFallback(_ context.Context, req *pb.SetFallbackRequest, _ ...grpc.CallOption) (*pb.SetFallbackResponse, error) {
	if req.Fallback == pb.Fallback_FALLBACK_PROXY && d.active == "" {
		return nil, status.Error(codes.FailedPrecondition, "select a config before using the proxy fallback")
	}
	d.settings.Fallback = req.Fallback
	return &pb.SetFallbackResponse{}, d.did("mode")
}

func (d *setupDaemon) ListSubscriptions(_ context.Context, req *pb.ListSubscriptionsRequest, _ ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	if !req.IncludeConfigs {
		d.t.Error("the daemon leaves the servers out unless it is asked for them")
	}
	all := slices.Clone(d.subs)
	if len(d.own) > 0 {
		all = append(all, &pb.Subscription{Id: masird.OwnServersID, Name: "My Servers", Local: true, Configs: d.own})
	}
	return &pb.ListSubscriptionsResponse{Subscriptions: all, SupportsLocalConfigs: true}, nil
}
func (d *setupDaemon) fetch(url string) ([]*pb.SubscriptionConfig, error) {
	names, ok := d.providers[url]
	if !ok {
		return nil, status.Error(codes.Unavailable, "fetch failed: "+url)
	}
	var out []*pb.SubscriptionConfig
	for _, n := range names {
		out = append(out, &pb.SubscriptionConfig{Id: d.newID(), Name: n})
	}
	return out, nil
}
func (d *setupDaemon) AddSubscription(_ context.Context, req *pb.AddSubscriptionRequest, _ ...grpc.CallOption) (*pb.AddSubscriptionResponse, error) {
	configs, err := d.fetch(req.Url)
	if err == nil {
		err = d.did("add subscription " + req.Name)
	}
	if err != nil {
		return nil, err
	}
	s := &pb.Subscription{Id: d.newID(), Name: req.Name, Url: req.Url, CustomUpdateIntervalMinutes: req.CustomUpdateIntervalMinutes, Configs: configs}
	d.subs = append(d.subs, s)
	return &pb.AddSubscriptionResponse{Subscription: s}, nil
}
func (d *setupDaemon) AlterSubscription(_ context.Context, req *pb.AlterSubscriptionRequest, _ ...grpc.CallOption) (*pb.AlterSubscriptionResponse, error) {
	i := slices.IndexFunc(d.subs, func(s *pb.Subscription) bool { return s.Id == req.Id })
	s := proto.Clone(d.subs[i]).(*pb.Subscription)
	if req.Name != nil {
		s.Name = *req.Name
	}
	if req.Url != nil {
		configs, err := d.fetch(*req.Url)
		if err != nil {
			return nil, err
		}
		s.Url, s.Configs = *req.Url, configs
	}
	if req.CustomUpdateIntervalMinutes != nil {
		s.CustomUpdateIntervalMinutes = *req.CustomUpdateIntervalMinutes
	}
	d.subs[i] = s
	return &pb.AlterSubscriptionResponse{Subscription: s}, d.did("alter subscription " + s.Name)
}
func (d *setupDaemon) RemoveSubscription(_ context.Context, req *pb.RemoveSubscriptionRequest, _ ...grpc.CallOption) (*pb.RemoveSubscriptionResponse, error) {
	d.subs = slices.DeleteFunc(d.subs, func(s *pb.Subscription) bool { return s.Id == req.Id })
	return &pb.RemoveSubscriptionResponse{}, d.did("remove subscription")
}

func (d *setupDaemon) ImportLocalConfigs(ctx context.Context, req *pb.ImportLocalConfigsRequest, _ ...grpc.CallOption) (*pb.ImportLocalConfigsResponse, error) {
	s, err := masird.ReadSetupServer(ctx, req.Text, req.Name, false)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c := &pb.SubscriptionConfig{Id: d.newID(), Name: s.Name, ContentId: s.ContentID}
	d.own = append([]*pb.SubscriptionConfig{c}, d.own...)
	d.ownJSON[c.Id] = s.JSON
	return &pb.ImportLocalConfigsResponse{Configs: []*pb.SubscriptionConfig{c}}, d.did("add server " + s.Name)
}
func (d *setupDaemon) AlterLocalConfig(ctx context.Context, req *pb.AlterLocalConfigRequest, _ ...grpc.CallOption) (*pb.AlterLocalConfigResponse, error) {
	i := slices.IndexFunc(d.own, func(c *pb.SubscriptionConfig) bool { return c.Id == req.ConfigId })
	raw := d.ownJSON[req.ConfigId]
	if req.Json != nil {
		raw = *req.Json
	}
	s, err := masird.ReadSetupServer(ctx, raw, req.GetName(), false)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	d.own[i] = &pb.SubscriptionConfig{Id: req.ConfigId, Name: s.Name, ContentId: s.ContentID}
	d.ownJSON[req.ConfigId] = s.JSON
	return &pb.AlterLocalConfigResponse{Config: d.own[i]}, d.did("alter server " + s.Name)
}
func (d *setupDaemon) RemoveLocalConfig(_ context.Context, req *pb.RemoveLocalConfigRequest, _ ...grpc.CallOption) (*pb.RemoveLocalConfigResponse, error) {
	d.own = slices.DeleteFunc(slices.Clone(d.own), func(c *pb.SubscriptionConfig) bool { return c.Id == req.ConfigId })
	return &pb.RemoveLocalConfigResponse{}, d.did("remove server")
}
func (d *setupDaemon) GetSubscriptionConfigJSON(_ context.Context, req *pb.GetSubscriptionConfigJSONRequest, _ ...grpc.CallOption) (*pb.GetSubscriptionConfigJSONResponse, error) {
	return &pb.GetSubscriptionConfigJSONResponse{Json: d.ownJSON[req.ConfigId]}, nil
}

func (d *setupDaemon) ListOutbounds(context.Context, *pb.ListOutboundsRequest, ...grpc.CallOption) (*pb.ListOutboundsResponse, error) {
	return &pb.ListOutboundsResponse{Outbounds: d.outbounds}, nil
}
func (d *setupDaemon) ListInbounds(context.Context, *pb.ListInboundsRequest, ...grpc.CallOption) (*pb.ListInboundsResponse, error) {
	return &pb.ListInboundsResponse{Inbounds: d.inbounds}, nil
}

// tagged is how the daemon keeps an item: with its tag inside.
func tagged(tag, raw string) *pb.TaggedConfig {
	var o map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &o)
	o["tag"], _ = json.Marshal(tag)
	b, _ := json.Marshal(o)
	return &pb.TaggedConfig{Tag: tag, Json: string(b)}
}
func (d *setupDaemon) AddOutbound(_ context.Context, req *pb.AddOutboundRequest, _ ...grpc.CallOption) (*pb.AddOutboundResponse, error) {
	d.outbounds = append(d.outbounds, tagged(req.Tag, req.OutboundJson))
	return &pb.AddOutboundResponse{}, d.did("add outbound " + req.Tag)
}
func (d *setupDaemon) AlterOutbound(_ context.Context, req *pb.AlterOutboundRequest, _ ...grpc.CallOption) (*pb.AlterOutboundResponse, error) {
	for i, o := range d.outbounds {
		if o.Tag == req.Tag {
			d.outbounds[i] = tagged(req.Tag, req.OutboundJson)
		}
	}
	return &pb.AlterOutboundResponse{}, d.did("alter outbound " + req.Tag)
}
func (d *setupDaemon) RemoveOutbound(_ context.Context, req *pb.RemoveOutboundRequest, _ ...grpc.CallOption) (*pb.RemoveOutboundResponse, error) {
	if slices.ContainsFunc(d.rules, func(r *pb.RoutingRule) bool { return r.Target == "outbound:"+req.Tag }) {
		return nil, status.Error(codes.FailedPrecondition, "in use")
	}
	d.outbounds = slices.DeleteFunc(d.outbounds, func(o *pb.TaggedConfig) bool { return o.Tag == req.Tag })
	return &pb.RemoveOutboundResponse{}, d.did("remove outbound " + req.Tag)
}
func (d *setupDaemon) AddInbound(_ context.Context, req *pb.AddInboundRequest, _ ...grpc.CallOption) (*pb.AddInboundResponse, error) {
	d.inbounds = append(d.inbounds, tagged(req.Tag, req.InboundJson))
	return &pb.AddInboundResponse{}, d.did("add inbound " + req.Tag)
}
func (d *setupDaemon) RemoveInbound(_ context.Context, req *pb.RemoveInboundRequest, _ ...grpc.CallOption) (*pb.RemoveInboundResponse, error) {
	d.inbounds = slices.DeleteFunc(d.inbounds, func(o *pb.TaggedConfig) bool { return o.Tag == req.Tag })
	return &pb.RemoveInboundResponse{}, d.did("remove inbound " + req.Tag)
}

func (d *setupDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{Rules: d.rules}, nil
}
func (d *setupDaemon) rule(tag string) int {
	return slices.IndexFunc(d.rules, func(r *pb.RoutingRule) bool { return r.RuleTag == tag })
}

// pin refuses a server that isn't there, and keeps the name of one that is.
func (d *setupDaemon) pin(r *pb.RoutingRule, w pb.MissingServer) error {
	r.TargetName, r.WhenMissing = "", pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	key, ok := strings.CutPrefix(r.Target, "config:")
	if !ok {
		return nil
	}
	list, _ := d.ListSubscriptions(context.Background(), &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	for _, s := range list.Subscriptions {
		for _, c := range s.Configs {
			if nodeKey(s.Id, c.Id) == key {
				r.TargetName, r.WhenMissing = c.Name, pb.MissingServer_MISSING_SERVER_BLOCK
				if w != pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
					r.WhenMissing = w
				}
				return nil
			}
		}
	}
	return status.Error(codes.NotFound, "no such server: "+key)
}
func (d *setupDaemon) AddRouting(_ context.Context, req *pb.AddRoutingRequest, _ ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	r := &pb.RoutingRule{RuleTag: req.RuleTag, RuleJson: req.RuleJson, Target: req.Target}
	if d.rule(req.RuleTag) >= 0 {
		return nil, status.Error(codes.AlreadyExists, "already exists")
	}
	if err := d.pin(r, req.WhenMissing); err != nil {
		return nil, err
	}
	if err := d.did("add rule " + req.RuleTag); err != nil {
		return nil, err
	}
	d.rules = append(d.rules, r)
	d.liveWhile = append(d.liveWhile, req.RuleTag+" "+req.RuleJson)
	return &pb.AddRoutingResponse{}, nil
}
func (d *setupDaemon) AlterRouting(_ context.Context, req *pb.AlterRoutingRequest, _ ...grpc.CallOption) (*pb.AlterRoutingResponse, error) {
	i := d.rule(req.RuleTag)
	r := proto.Clone(d.rules[i]).(*pb.RoutingRule)
	if req.RuleJson != nil {
		r.RuleJson = *req.RuleJson
	}
	was := r.WhenMissing
	if req.Target != nil {
		r.Target = *req.Target
		if err := d.pin(r, req.WhenMissing); err != nil {
			return nil, err
		}
	} else if was != pb.MissingServer_MISSING_SERVER_UNSPECIFIED && req.WhenMissing != pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		r.WhenMissing = req.WhenMissing
	}
	if err := d.did("alter rule " + req.RuleTag); err != nil {
		return nil, err
	}
	d.rules = slices.Clone(d.rules)
	d.rules[i] = r
	return &pb.AlterRoutingResponse{}, nil
}
func (d *setupDaemon) SetRuleEnabled(_ context.Context, req *pb.SetRuleEnabledRequest, _ ...grpc.CallOption) (*pb.SetRuleEnabledResponse, error) {
	if err := d.did(fmt.Sprintf("enable rule %s %v", req.RuleTags[0], req.Enabled)); err != nil {
		return nil, err
	}
	i := d.rule(req.RuleTags[0])
	r := proto.Clone(d.rules[i]).(*pb.RoutingRule)
	r.Disabled, r.DisabledReason = !req.Enabled, req.Reason
	d.rules = slices.Clone(d.rules)
	d.rules[i] = r
	return &pb.SetRuleEnabledResponse{}, nil
}
func (d *setupDaemon) MoveRouting(_ context.Context, req *pb.MoveRoutingRequest, _ ...grpc.CallOption) (*pb.MoveRoutingResponse, error) {
	i := d.rule(req.RuleTag)
	r := d.rules[i]
	rest := slices.Delete(slices.Clone(d.rules), i, i+1)
	d.rules = slices.Insert(rest, min(int(req.Index), len(rest)), r)
	return &pb.MoveRoutingResponse{}, d.did("move rule " + req.RuleTag)
}
func (d *setupDaemon) RemoveRouting(_ context.Context, req *pb.RemoveRoutingRequest, _ ...grpc.CallOption) (*pb.RemoveRoutingResponse, error) {
	d.rules = slices.DeleteFunc(slices.Clone(d.rules), func(r *pb.RoutingRule) bool { return r.RuleTag == req.RuleTag })
	return &pb.RemoveRoutingResponse{}, d.did("remove rule " + req.RuleTag)
}

func (d *setupDaemon) GetActiveConfig(context.Context, *pb.GetActiveConfigRequest, ...grpc.CallOption) (*pb.GetActiveConfigResponse, error) {
	out := &pb.GetActiveConfigResponse{}
	out.SubscriptionId, out.ConfigId = splitKey(d.active)
	return out, nil
}
func (d *setupDaemon) SelectConfig(_ context.Context, req *pb.SelectConfigRequest, _ ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	if err := d.did("select"); err != nil {
		return nil, err
	}
	d.active = nodeKey(req.SubscriptionId, req.ConfigId)
	return &pb.SelectConfigResponse{}, nil
}

const (
	homeJSON = `{"protocol":"trojan","settings":{"servers":[{"address":"home.example","port":443,"password":"secret-home"}]},"streamSettings":{"network":"tcp","security":"tls"},"tag":"Home"}`
	labJSON  = `{"protocol":"trojan","settings":{"servers":[{"address":"lab.example","port":8443,"password":"secret-lab"}]},"streamSettings":{"network":"tcp","security":"tls"},"tag":"Lab"}`
)

// fullSetup has something in every section, and each kind of reference and rule.
const fullSetup = `{
  "version": 1,
  "settings": {"mixedPort": 7891, "allowLan": true, "dnsServers": ["9.9.9.9"], "routingMode": "direct", "alwaysOnProxy": true, "analytics": false},
  "subscriptions": [
    {"name": "One", "url": "https://one.example/token-1", "interval": 360},
    {"name": "Two", "url": "https://two.example/token-2"}
  ],
  "servers": [{"name": "Home", "config": ` + homeJSON + `}, {"name": "Lab", "config": ` + labJSON + `}],
  "outbounds": [{"tag": "exit", "config": {"protocol": "freedom", "settings": {}}}],
  "inbounds": [{"tag": "extra", "config": {"listen": "127.0.0.1", "port": 1089, "protocol": "socks", "settings": {}}}],
  "rules": [
    {"name": "ads", "match": {"domain": ["ads.example"]}, "target": "block"},
    {"name": "second-berlin", "match": {"domain": ["b.example"], "port": "443"}, "via": {"subscription": "One", "server": "Berlin", "number": 2}, "ifMissing": "proxy"},
    {"name": "home", "match": {"ip": ["10.1.0.0/16"]}, "via": {"server": "Home"}, "ifMissing": "block"},
    {"name": "off", "match": {"network": "udp"}, "target": "block", "disabled": true, "disabledReason": "testing"},
    {"name": "custom", "match": {"domain": ["c.example"]}, "target": "outbound:exit"}
  ],
  "active": {"subscription": "Two", "server": "Rome"}
}`

func runSetup(t *testing.T, d *setupDaemon, doc string, argv ...string) (out, diagnostic string, code int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "setup.json")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	d.calls = nil
	return runJSONCommand(t, d, append([]string{"apply", path}, argv...)...)
}

func exported(t *testing.T, d *setupDaemon, argv ...string) string {
	t.Helper()
	out, diagnostic, code := runJSONCommand(t, d, append([]string{"export"}, argv...)...)
	if code != 0 || diagnostic != "" {
		t.Fatalf("export: exit %d: %s", code, diagnostic)
	}
	return out
}

// applied is a daemon with fullSetup in place.
func applied(t *testing.T) *setupDaemon {
	t.Helper()
	d := newSetupDaemon(t)
	if out, diagnostic, code := runSetup(t, d, fullSetup); code != 0 {
		t.Fatalf("apply: exit %d\n%s\n%s", code, out, diagnostic)
	}
	return d
}

func unchanged(t *testing.T, d *setupDaemon) {
	t.Helper()
	if len(d.calls) > 0 {
		t.Errorf("it changed something: %q", d.calls)
	}
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%q is missing from:\n%s", w, text)
		}
	}
}

func ruleNames(d *setupDaemon) string {
	var names []string
	for _, r := range d.rules {
		names = append(names, r.RuleTag)
	}
	return strings.Join(names, " ")
}

func TestASetupSurvivesTheTripToAnotherMachine(t *testing.T) {
	first := applied(t)
	doc := exported(t, first)
	second := newSetupDaemon(t)
	second.ids = 1000 // no id is the same there
	if _, diagnostic, code := runSetup(t, second, doc); code != 0 {
		t.Fatalf("exit %d: %s", code, diagnostic)
	}
	if got := exported(t, second); got != doc {
		t.Fatalf("the second machine exports something else:\n%s\nwant:\n%s", got, doc)
	}

	if got := ruleNames(second); got != "ads second-berlin home off custom" {
		t.Errorf("rules in order: %s", got)
	}
	pinned := second.rules[1]
	if want := "config:" + nodeKey(second.subs[0].Id, second.subs[0].Configs[2].Id); pinned.Target != want || pinned.WhenMissing != pb.MissingServer_MISSING_SERVER_USE_SELECTED {
		t.Errorf("the rule for the second Berlin: %v, want %s", pinned, want)
	}
	if off := second.rules[3]; !off.Disabled || off.DisabledReason != "testing" || !strings.Contains(off.RuleJson, "udp") {
		t.Errorf("the rule that is off: %v", off)
	}
	for _, live := range second.liveWhile {
		if strings.HasPrefix(live, "off ") && live != "off "+matchesNothing {
			t.Errorf("a rule that is off was live for a moment: %s", live)
		}
	}
	if second.settings.Power || second.settings.Tun {
		t.Error("applying a setup connected")
	}
	// Whatever unmatched traffic and an always-on proxy need is there before they are switched.
	if last := second.calls[len(second.calls)-3:]; !slices.Equal(last, []string{"select", "mode", "settings"}) {
		t.Errorf("the last requests: %q", last)
	}
}

func TestApplyingTwiceChangesNothing(t *testing.T) {
	d := applied(t)
	for _, doc := range []string{fullSetup, exported(t, d)} {
		for _, argv := range [][]string{nil, {"--prune"}, {"--exit-code"}} {
			out, diagnostic, code := runSetup(t, d, doc, argv...)
			if code != 0 || !strings.Contains(out, "Nothing to change") || diagnostic != "" {
				t.Errorf("%v: exit %d\n%s%s", argv, code, out, diagnostic)
			}
			unchanged(t, d)
		}
	}
}

func TestAShareLinkIsRecognizedNextTime(t *testing.T) {
	d := newSetupDaemon(t)
	doc := `{"version":1,"servers":[{"name":"Linked","link":"trojan://pw@link.example:443?security=tls&sni=link.example#Other%20name"}]}`
	if _, diagnostic, code := runSetup(t, d, doc); code != 0 || len(d.own) != 1 || d.own[0].Name != "Linked" {
		t.Fatalf("exit %d, %v: %s", code, d.own, diagnostic)
	}
	runSetup(t, d, doc)
	unchanged(t, d)
}

func TestDryRunOnlyTells(t *testing.T) {
	d := newSetupDaemon(t)
	out, _, code := runSetup(t, d, fullSetup, "--dry-run")
	unchanged(t, d)
	if code != 0 {
		t.Errorf("exit %d", code)
	}
	contains(t, out, `+ subscription "One": one.example, refreshed every 6h`, `+ server "Home"`, "~ setting mixedPort: 7890 → 7891",
		`+ rule "ads": goes to block`, `+ rule "second-berlin": goes to "Berlin" (number 2) of "One", looked up once it is here; uses the active proxy if it disappears`,
		`~ active server: "Rome" of "Two"`, "Nothing was changed.")
	for _, secret := range []string{"token-1", "secret-home"} {
		if strings.Contains(out, secret) {
			t.Errorf("the output has %q:\n%s", secret, out)
		}
	}
	if _, _, code = runSetup(t, d, fullSetup, "--dry-run", "--exit-code"); code != exitSetupChanged {
		t.Errorf("--exit-code: %d", code)
	}

	// What it says is what applying then does.
	planned, _, _ := runSetup(t, d, fullSetup, "--dry-run", "--json")
	done, _, _ := runSetup(t, d, fullSetup, "--json")
	var a, b applyResult
	if json.Unmarshal([]byte(planned), &a) != nil || json.Unmarshal([]byte(done), &b) != nil {
		t.Fatalf("not JSON:\n%s\n%s", planned, done)
	}
	if !a.DryRun || b.DryRun || !a.Changed || !b.Changed || len(a.Changes) != len(b.Changes) {
		t.Errorf("planned %d changes, made %d", len(a.Changes), len(b.Changes))
	}
}

func TestWhatTheFileChanges(t *testing.T) {
	d := applied(t)
	pinnedServer := d.own[0].Id
	doc := strings.NewReplacer(
		`"mixedPort": 7891`, `"mixedPort": 7892`,
		`"name": "One", "url": "https://one.example/token-1", "interval": 360`, `"name": "Uno", "url": "https://one.example/token-1"`,
		`"subscription": "One"`, `"subscription": "Uno"`,
		`"password":"secret-home"`, `"password":"changed"`,
		`["ads.example"]`, `["ads.example","more.example"]`,
		`"target": "block", "disabled": true, "disabledReason": "testing"`, `"target": "direct"`,
		`"server": "Rome"`, `"server": "Oslo"`,
	).Replace(fullSetup)
	out, diagnostic, code := runSetup(t, d, doc)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, diagnostic)
	}
	contains(t, out, `~ subscription "One": renamed to "Uno", refreshed as the subInterval setting says`, `~ server "Home": new settings`,
		`~ setting mixedPort: 7891 → 7892`, `~ rule "ads": matches domain +more.example`, `~ rule "off": goes to direct`, `~ rule "off": turned on`,
		`~ active server: "Rome" of "Two" → "Oslo" of "Two"`, "The setup is in place: 7 changes.")
	if d.own[0].Id != pinnedServer {
		t.Error("changing a server gave it a new id, which rules pinned to it don't follow")
	}
	if runSetup(t, d, doc); len(d.calls) > 0 {
		t.Errorf("a second time: %q", d.calls)
	}

	// A new address under the same name is the same subscription.
	d.providers["https://one.example/new-token"] = []string{"Berlin", "Berlin"}
	id := d.subs[0].Id
	out, diagnostic, code = runSetup(t, d, strings.ReplaceAll(doc, "token-1", "new-token"))
	if code != 0 || len(d.subs) != 2 || d.subs[0].Id != id || d.subs[0].Url != "https://one.example/new-token" {
		t.Errorf("a new address: exit %d, %v\n%s", code, d.subs, diagnostic)
	}
	contains(t, out, `~ subscription "Uno": a new address at one.example`)
}

func TestWhatTheFileDoesntHave(t *testing.T) {
	small := `{"version":1,"settings":{},"subscriptions":[{"name":"Two","url":"https://two.example/token-2"}],"servers":[],"outbounds":[],"inbounds":[],
		"rules":[{"name":"custom","match":{"domain":["c.example"]},"target":"direct"}],"active":{"subscription":"Two","server":"Rome"}}`
	d := applied(t)
	out, _, code := runSetup(t, d, small)
	if code != 0 || ruleNames(d) != "custom ads second-berlin home off" {
		t.Errorf("exit %d, rules in order: %s", code, ruleNames(d))
	}
	contains(t, out, "--prune removes them", `subscription "One"`, `server "Lab"`, `outbound "exit"`, `inbound "extra"`, `rule "ads"`, "setting mixedPort: 7891")
	if len(d.subs) != 2 || len(d.own) != 2 || len(d.outbounds) != 1 || d.settings.ProxyPort != 7891 {
		t.Error("something was removed without --prune")
	}

	// A section that isn't there says nothing about its subject.
	out, diagnostic, code := runSetup(t, d, `{"version":1,"inbounds":[]}`, "--prune")
	if code != 0 || !slices.Equal(d.calls, []string{"remove inbound extra"}) {
		t.Errorf("exit %d, %q\n%s%s", code, d.calls, out, diagnostic)
	}

	// The daemon refuses to remove an outbound in use, so it isn't asked to.
	d = applied(t)
	out, diagnostic, code = runSetup(t, d, `{"version":1,"outbounds":[]}`, "--prune")
	if code != 0 || len(d.calls) > 0 || !strings.Contains(out, `outbound "exit": the rule "custom" uses it`) {
		t.Errorf("exit %d, %q\n%s%s", code, d.calls, out, diagnostic)
	}

	out, diagnostic, code = runSetup(t, d, small, "--prune")
	if code != 0 || len(d.subs) != 1 || len(d.own) != 0 || len(d.outbounds) != 0 || ruleNames(d) != "custom" || d.settings.ProxyPort != 7890 {
		t.Fatalf("exit %d: %v\n%s%s", code, d.calls, out, diagnostic)
	}
	if d.settings.Analytics {
		t.Error("--prune turned analytics back on")
	}
	contains(t, out, `- rule "ads"`, `- subscription "One"`, "~ setting mixedPort: 7891 → 7890", "setting analytics: off")
	runSetup(t, d, small, "--prune")
	unchanged(t, d)
}

func TestAFileThatCantBeAppliedChangesNothing(t *testing.T) {
	rule := func(r string) string { return `{"version":1,"rules":[` + r + `]}` }
	for name, tc := range map[string]struct {
		doc  string
		want []string
	}{
		"empty":                        {``, []string{"empty"}},
		"not JSON":                     {"{\"version\":1,\n\"rules\":[}", []string{"isn't valid JSON", "line 2"}},
		"trailing text":                {`{"version":1} {}`, []string{"isn't valid JSON"}},
		"no version":                   {`{"rules":[]}`, []string{`"version": 1`}},
		"a newer version":              {`{"version":2,"future":true}`, []string{"newer masir", "masir update"}},
		"a bad version":                {`{"version":"1"}`, []string{`"version" is a number`}},
		"an unknown field":             {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/token-1","Interval":5}],"rulez":[]}`, []string{`subscriptions[0].Interval isn't a field`, `did you mean "interval"`, "rulez"}},
		"a field twice":                {`{"version":1,"rules":[],"rules":[]}`, []string{"rules is there twice"}},
		"a wrong type":                 {`{"version":1,"rules":{}}`, []string{"rules has the wrong type: object"}},
		"a null section":               {`{"version":1,"rules":null,"settings":null}`, []string{"rules is null", "settings is null"}},
		"a bad matcher":                {rule(`{"name":"a","match":{"port":"abc"},"target":"direct"}`), []string{`Rule "a"`}},
		"a missing geosite":            {rule(`{"name":"a","match":{"domain":["geosite:netflix"]},"target":"direct"}`), []string{`Rule "a"`, "geosite.dat"}},
		"no match":                     {rule(`{"name":"a","target":"direct"}`), []string{`Rule "a": it has no match`}},
		"an outbound inside the match": {rule(`{"name":"a","match":{"port":"1","outboundTag":"x"},"target":"direct"}`), []string{"outboundTag"}},
		"two targets":                  {rule(`{"name":"a","match":{"port":"1"},"target":"direct","via":{"server":"x"}}`), []string{"not both"}},
		"a machine's own id":           {rule(`{"name":"a","match":{"port":"1"},"target":"config:a/b"}`), []string{"Name the server in via"}},
		"a missing outbound":           {rule(`{"name":"a","match":{"port":"1"},"target":"outbound:nope"}`), []string{`target outbound "nope": not found`}},
		"a rule twice":                 {rule(`{"name":"a","match":{"port":"1"},"target":"direct"},{"name":"a","match":{"port":"2"},"target":"direct"}`), []string{"there twice"}},
		"ifMissing for nothing":        {rule(`{"name":"a","match":{"port":"1"},"target":"direct","ifMissing":"block"}`), []string{"ifMissing"}},
		"an unknown subscription":      {rule(`{"name":"a","match":{"port":"1"},"via":{"subscription":"Won","server":"Berlin"}}`), []string{`no subscription is called "Won"`}},
		"an unknown server":            {`{"version":1,"active":{"server":"Nope"}}`, []string{`no server of your own called "Nope"`}},
		"an unknown setting":           {`{"version":1,"settings":{"mixedProt":1}}`, []string{`Unknown setting "mixedProt"`}},
		"a setting's alias":            {`{"version":1,"settings":{"port":1}}`, []string{`as "mixedPort"`}},
		"a bad setting":                {`{"version":1,"settings":{"mixedPort":70000,"allowLan":"maybe"}}`, []string{"mixedPort", "allowLan"}},
		"proxy without a server":       {`{"version":1,"settings":{"routingMode":"proxy"}}`, []string{"routingMode", "active"}},
		"an address twice":             {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/token-1"},{"name":"B","url":" https://one.example/token-1"}]}`, []string{"same url"}},
		"a bad interval":               {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/token-1","interval":1}]}`, []string{"interval"}},
		"a bad server":                 {`{"version":1,"servers":[{"name":"X","link":"vless://nonsense"}]}`, []string{`Server "X"`}},
		"two servers in one":           {`{"version":1,"servers":[{"name":"X","config":{"outbounds":[` + homeJSON + `,` + labJSON + `]}}]}`, []string{"one server, not 2"}},
		"a bad outbound":               {`{"version":1,"outbounds":[{"tag":"direct","config":{"protocol":"freedom"}}]}`, []string{"reserved"}},
		"a bad inbound":                {`{"version":1,"inbounds":[{"tag":"x","config":{"protocol":"nope"}}]}`, []string{`Inbound "x"`}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newSetupDaemon(t)
			d.settings.Fallback = pb.Fallback_FALLBACK_DIRECT
			out, diagnostic, code := runSetup(t, d, tc.doc)
			if code != exitInvalidSetup || out != "" {
				t.Errorf("exit %d, stdout %q", code, out)
			}
			contains(t, diagnostic, append(tc.want, "Nothing was changed.")...)
			if strings.Contains(diagnostic, "token-1") {
				t.Errorf("an address is shown:\n%s", diagnostic)
			}
			unchanged(t, d)
		})
	}
}

func TestRedactedSetup(t *testing.T) {
	d := applied(t)
	d.settings.DohDns = "https://dns.example/my-account"
	doc := exported(t, d, "--redact")
	for _, secret := range []string{"token-1", "token-2", "secret-home", "home.example", "my-account"} {
		if strings.Contains(doc, secret) {
			t.Errorf("a redacted setup has %q:\n%s", secret, doc)
		}
	}
	contains(t, doc, `"name": "One"`, `"name": "second-berlin"`)
	for _, d := range []*setupDaemon{d, newSetupDaemon(t)} {
		_, diagnostic, code := runSetup(t, d, doc)
		if code != exitInvalidSetup {
			t.Errorf("exit %d", code)
		}
		contains(t, diagnostic, `Subscription "One": its secret was left out`, `Server "Home": its secret`, `Outbound "exit": its secret`, `Inbound "extra": its secret`, "settings.dohDns: its secret")
		unchanged(t, d)
	}
}

func TestAFailureSaysWhatIsApplied(t *testing.T) {
	d := newSetupDaemon(t)
	d.failOn = "add rule home"
	out, diagnostic, code := runSetup(t, d, fullSetup)
	if code != exitSetupPartial {
		t.Errorf("exit %d", code)
	}
	done, left, _ := strings.Cut(diagnostic, "Not applied:")
	contains(t, diagnostic, `Couldn't add the rule "home".`, "Apply the file again")
	contains(t, done, `subscription "One"`, `server "Home"`, "setting mixedPort", `rule "ads"`, `rule "second-berlin"`)
	contains(t, left, `rule "home"`, `rule "off"`, `rule "custom"`, "active server", "setting routingMode", "setting alwaysOnProxy")
	contains(t, out, `+ rule "ads"`)
	if strings.Contains(left, `rule "ads"`) || strings.Contains(done, `rule "home":`) {
		t.Errorf("a rule is on the wrong side:\n%s", diagnostic)
	}

	// The rest goes in once the cause is gone, and nothing twice.
	d.failOn = ""
	if out, diagnostic, code = runSetup(t, d, fullSetup); code != 0 || slices.Contains(d.calls, "add rule ads") || ruleNames(d) != "ads second-berlin home off custom" {
		t.Errorf("exit %d, %q\n%s%s", code, d.calls, out, diagnostic)
	}

	// Nothing is applied when the first request fails, which is another exit code.
	d = newSetupDaemon(t)
	d.providers = nil
	_, diagnostic, code = runSetup(t, d, fullSetup)
	if code != 1 || strings.Contains(diagnostic, "token-1") {
		t.Errorf("exit %d", code)
	}
	contains(t, diagnostic, `Couldn't add the subscription "One".`, "Nothing was changed.")
	unchanged(t, d)

	d = newSetupDaemon(t)
	d.failOn = "select"
	out, diagnostic, code = runSetup(t, d, fullSetup, "--json")
	var res applyResult
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != exitSetupPartial || !json.Valid([]byte(diagnostic)) {
		t.Fatalf("exit %d, %v\n%s\n%s", code, err, out, diagnostic)
	}
	if len(res.NotApplied) != 3 || res.NotApplied[0].Kind != "active server" || !strings.Contains(diagnostic, `"code":"partly_applied"`) {
		t.Errorf("not applied: %v\n%s", res.NotApplied, diagnostic)
	}
}

// A rule that is added turned off takes three requests. One that fails leaves no trace of it.
func TestAHalfAddedRuleIsTakenBack(t *testing.T) {
	d := newSetupDaemon(t)
	d.failOn = "alter rule off"
	if _, _, code := runSetup(t, d, fullSetup); code != exitSetupPartial || ruleNames(d) != "ads second-berlin home" {
		t.Errorf("exit %d, rules: %s", code, ruleNames(d))
	}
}

func TestAServerThatIsNotInItsSubscription(t *testing.T) {
	d := newSetupDaemon(t)
	d.providers["https://one.example/token-1"] = []string{"Berlin"}
	_, diagnostic, code := runSetup(t, d, fullSetup)
	if code != exitSetupPartial || ruleNames(d) != "ads home off custom" || d.active == "" {
		t.Errorf("exit %d, rules: %s", code, ruleNames(d))
	}
	contains(t, diagnostic, `Rule "second-berlin": there is no number 2, only 1 server called "Berlin"`, "Everything else in the file is in place.")
	if _, _, code = runSetup(t, d, fullSetup); code != exitSetupPartial {
		t.Errorf("the second time: exit %d", code)
	}
	unchanged(t, d)

	d.providers["https://one.example/token-1"] = []string{"Berlin", "Berlin"}
	d.subs = nil
	_, diagnostic, _ = runSetup(t, d, strings.ReplaceAll(fullSetup, `, "number": 2`, ""))
	contains(t, diagnostic, `2 servers are called "Berlin"; add a number`)
}

// On the machine it comes from, a file applies without a change even when a rule there lost
// its server.
func TestExportOfARuleThatLostItsServer(t *testing.T) {
	for name, lose := range map[string]func(*setupDaemon){
		"server":       func(d *setupDaemon) { d.subs[0].Configs = d.subs[0].Configs[1:2] },
		"subscription": func(d *setupDaemon) { d.subs = d.subs[1:] },
		"own server":   func(d *setupDaemon) { d.own = d.own[1:] },
	} {
		t.Run(name, func(t *testing.T) {
			d := applied(t)
			lose(d)
			doc, diagnostic, code := runJSONCommand(t, d, "export")
			if code != 0 || !strings.Contains(diagnostic, "isn't there any more") {
				t.Errorf("exit %d: %s", code, diagnostic)
			}
			out, diagnostic, code := runSetup(t, d, doc, "--prune")
			if code != 0 {
				t.Errorf("exit %d\n%s%s", code, out, diagnostic)
			}
			unchanged(t, d)
		})
	}
}

func TestExportLeavesOutAnActiveServerThatIsGone(t *testing.T) {
	d := applied(t)
	d.active, d.stale = nodeKey(d.subs[1].Id, "gone"), "Rome"
	doc, diagnostic, _ := runJSONCommand(t, d, "export")
	contains(t, diagnostic, `the active server "Rome"`)
	if strings.Contains(doc, `"active"`) {
		t.Errorf("it is in the file:\n%s", doc)
	}
	out, _, _ := runSetup(t, d, fullSetup, "--dry-run")
	contains(t, out, `active server: "Rome", which is gone, → "Rome" of "Two"`)
}

func TestExportSettings(t *testing.T) {
	d := newSetupDaemon(t)
	var f setupFile
	if err := json.Unmarshal([]byte(exported(t, d)), &f); err != nil || len(f.Settings) != 0 {
		t.Errorf("settings at their default: %v, %v", f.Settings, err)
	}
	if err := json.Unmarshal([]byte(exported(t, d, "--all-settings")), &f); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range settingsTable {
		if !s.deprecated {
			want = append(want, s.key)
		}
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(f.Settings)); !slices.Equal(got, want) {
		t.Errorf("all settings: %v, want %v", got, want)
	}
}

func TestExportToAFile(t *testing.T) {
	d := applied(t)
	want := exported(t, d)
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := path
	if runtime.GOOS != "windows" {
		link = filepath.Join(dir, "link.json")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
	}
	out, diagnostic, code := runJSONCommand(t, d, "export", "-o", link)
	if code != 0 || strings.Contains(out, "version") {
		t.Fatalf("exit %d\n%s%s", code, out, diagnostic)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("the file has %q, %v", got, err)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 2 {
		t.Errorf("something is left in the folder: %v", entries)
	}
	if _, diagnostic, code = runJSONCommand(t, d, "export", "-o", filepath.Join(dir, "no", "such")); code != 1 {
		t.Errorf("a folder that isn't there: exit %d, %s", code, diagnostic)
	}
}

// The note about secrets is for a person, and never in the document.
func TestExportSaysItHoldsSecrets(t *testing.T) {
	old := noteReader
	t.Cleanup(func() { noteReader = old })
	noteReader = func() bool { return true }
	d := applied(t)
	out, diagnostic, _ := runJSONCommand(t, d, "export")
	if !json.Valid([]byte(out)) || strings.Count(diagnostic, "\n") != 1 || !strings.Contains(diagnostic, "--redact") {
		t.Errorf("stderr %q", diagnostic)
	}
	if exported(t, d, "--redact") == "" || exported(t, newSetupDaemon(t)) == "" {
		t.Error("no document")
	}
}

func TestApplyReadsStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
	go func() {
		_, _ = w.WriteString(`{"version":1,"settings":{"mixedPort":7999}}`)
		w.Close()
	}()
	d := newSetupDaemon(t)
	if _, diagnostic, code := runJSONCommand(t, d, "apply", "-"); code != 0 || d.settings.ProxyPort != 7999 {
		t.Errorf("exit %d, port %d: %s", code, d.settings.ProxyPort, diagnostic)
	}
	if _, diagnostic, code := runJSONCommand(t, d, "apply", filepath.Join(t.TempDir(), "nope.json")); code != 1 || !strings.Contains(diagnostic, "can't read the setup") {
		t.Errorf("a missing file: exit %d, %s", code, diagnostic)
	}
}

func TestStoppingHalfway(t *testing.T) {
	res := &applyResult{Changes: []setupChange{{Op: "add", Kind: "rule", Name: "a"}}}
	left := []setupStep{{changes: []setupChange{{Op: "add", Kind: "rule", Name: "b"}}}}
	err := stopped("x", context.Canceled, left, res)
	var ce *codedError
	if !errors.As(err, &ce) || ce.code != 130 || !strings.Contains(err.Error(), `rule "b"`) {
		t.Errorf("after a change: %v", err)
	}
	if err := stopped("x", context.Canceled, left, &applyResult{}); err != context.Canceled {
		t.Errorf("before any: %v", err)
	}
	// Nobody knows whether a request without an answer was carried out.
	err = stopped("x", status.Error(codes.DeadlineExceeded, "too slow"), left, &applyResult{})
	if !errors.As(err, &ce) || ce.code != exitSetupPartial || strings.Contains(err.Error(), "Nothing was changed") {
		t.Errorf("no answer: %v", err)
	}
}

func TestTheDocumentedFileIsValid(t *testing.T) {
	page, err := os.ReadFile(filepath.FromSlash("../../docs/setup-file.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(strings.ReplaceAll(string(page), "\r\n", "\n"), "```json\n")
	doc, _, _ := strings.Cut(rest, "```")
	f, err := parseSetup([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if _, problems := f.check(false); len(problems) > 0 || len(f.Rules) != 3 {
		t.Errorf("%d rules, %q", len(f.Rules), problems)
	}
}

func TestMovesReachTheOrderWithFewSteps(t *testing.T) {
	run := func(order, want []string) int {
		moves := movesTo(order, want)
		cur := slices.Clone(order)
		for _, m := range moves { // as the daemon's MoveRule does
			cur = slices.DeleteFunc(cur, func(n string) bool { return n == m.name })
			cur = slices.Insert(cur, m.to, m.name)
		}
		if !slices.Equal(cur, want) {
			t.Fatalf("%v → %v gave %v", order, want, cur)
		}
		return len(moves)
	}
	if n := run([]string{"a", "b", "c", "d"}, []string{"b", "c", "d", "a"}); n != 1 {
		t.Errorf("one rule moved to the end took %d moves", n)
	}
	for range 200 {
		order := strings.Split("abcdefgh", "")
		want := slices.Clone(order)
		rand.Shuffle(len(want), func(i, j int) { want[i], want[j] = want[j], want[i] })
		run(order, want)
	}
}

func TestApplyCompletesFileNames(t *testing.T) {
	for argv, want := range map[string]string{"apply": ":0", "apply|x.json": ":4"} {
		out, _, _ := runJSONCommand(t, newSetupDaemon(t), append(append([]string{"__complete"}, strings.Split(argv, "|")...), "")...)
		if !strings.HasSuffix(strings.TrimSpace(out), want) {
			t.Errorf("%s: %q, want %s", argv, out, want)
		}
	}
}
