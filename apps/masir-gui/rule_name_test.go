package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// namingDaemon keeps the rules it is given and, as the daemon does, refuses a name that a
// rule has or that is one of its own.
type namingDaemon struct {
	*fakeDaemon
	added []*pb.AddRoutingRequest
}

var typeableName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func (f *namingDaemon) AddRouting(_ context.Context, req *pb.AddRoutingRequest, _ ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	if !typeableName.MatchString(req.RuleTag) || strings.HasPrefix(req.RuleTag, "masir-") {
		return nil, status.Errorf(codes.InvalidArgument, "rule tag %q is reserved", req.RuleTag)
	}
	if slices.ContainsFunc(f.rules, func(r *pb.RoutingRule) bool { return r.RuleTag == req.RuleTag }) {
		return nil, status.Errorf(codes.AlreadyExists, "rule %q: already exists", req.RuleTag)
	}
	f.added = append(f.added, req)
	f.rules = append([]*pb.RoutingRule{{RuleTag: req.RuleTag, RuleJson: req.RuleJson, Target: req.Target}}, f.rules...)
	return &pb.AddRoutingResponse{}, nil
}

func newNamingApp(t *testing.T) (*app, *namingDaemon) {
	t.Helper()
	f := &namingDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	return a, f
}

// saveNewRule writes a rule in the editor, as a person does, and returns the name it got.
func saveNewRule(t *testing.T, a *app, f *namingDaemon, key, value, target string) string {
	t.Helper()
	before := len(f.added)
	a.newRule()
	a.rulePage.values[key], a.rulePage.target = value, target
	a.saveRule()
	if a.rulePage.busy || a.rulePage.err != "" || len(f.added) != before+1 {
		t.Fatalf("not saved: busy %v, error %q", a.rulePage.busy, a.rulePage.err)
	}
	return f.added[before].RuleTag
}

// The editor names each rule of the table as `masir rules add` does: the command line's
// tests read it too.
func TestTheEditorNamesRulesAsTheCommandLineDoes(t *testing.T) {
	raw, err := os.ReadFile("../../libs/masir-core/rulename/testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var table []struct {
		Rule, Target, Server, Name string
		Match                      map[string]any
		Taken                      []string
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	for _, tc := range table {
		t.Run(tc.Rule, func(t *testing.T) {
			f := &namingDaemon{fakeDaemon: ukServers()}
			f.rules = nil
			for _, name := range tc.Taken {
				f.rules = append(f.rules, &pb.RoutingRule{RuleTag: name, RuleJson: `{"port":"1"}`, Target: "direct"})
			}
			if tc.Server != "" {
				f.configs["s1"][0].Name = tc.Server
			}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.refreshUI()
			a.newRule()
			for key, value := range tc.Match {
				if list, ok := value.([]any); ok {
					lines := make([]string, len(list))
					for i, v := range list {
						lines[i] = v.(string)
					}
					a.rulePage.values[key] = strings.Join(lines, "\n")
				} else {
					a.rulePage.values[key] = value.(string)
				}
			}
			a.rulePage.target = tc.Target
			a.saveRule()
			if a.rulePage.err != "" || len(f.added) != 1 {
				t.Fatalf("not saved: %q", a.rulePage.err)
			}
			if got := f.added[0].RuleTag; got != tc.Name {
				t.Errorf("named %q, want %q", got, tc.Name)
			}
		})
	}
}

func TestRulesThatWouldShareANameAreNumbered(t *testing.T) {
	a, f := newNamingApp(t)
	for _, want := range []string{"example-com-proxy", "example-com-proxy-2", "example-com-proxy-3"} {
		if got := saveNewRule(t, a, f, "domain", "domain:example.com", "proxy"); got != want {
			t.Fatalf("named %q, want %q", got, want)
		}
	}
}

// The command line adds a rule and the app hasn't read the list again yet. The person has
// no name to change, so the app moves to the next one.
func TestANameTakenSinceTheListWasReadIsPassedOver(t *testing.T) {
	a, f := newNamingApp(t)
	f.rules = append(f.rules, &pb.RoutingRule{RuleTag: "example-com-proxy"}, &pb.RoutingRule{RuleTag: "example-com-proxy-2"})
	if got := saveNewRule(t, a, f, "domain", "domain:example.com", "proxy"); got != "example-com-proxy-3" {
		t.Fatalf("named %q", got)
	}
	if a.ruleByTag("example-com-proxy-3") == nil {
		t.Fatal("the rule isn't listed under the name it got")
	}
}

func TestEditingKeepsTheRuleName(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	named := &pb.RoutingRule{RuleTag: "Work apps", RuleJson: `{"domain":["domain:old.test"]}`, Target: "direct"}
	a.rules.rules = append(a.rules.rules, named)
	a.editRule(named)
	a.rulePage.values["domain"], a.rulePage.target = "domain:new.test", "block"
	a.saveRule()
	if f.alter == nil || f.alter.RuleTag != "Work apps" || f.alter.NewRuleTag != nil {
		t.Fatalf("the edit renamed the rule: %+v", f.alter)
	}
	if r := a.ruleByTag("Work apps"); r == nil || r.Target != "block" {
		t.Fatalf("the rule is not listed as it was saved: %+v", r)
	}
}

func TestRuleEditorAsksForNoName(t *testing.T) {
	for name, open := range map[string]func(*app){
		"new":  (*app).newRule,
		"edit": func(a *app) { a.editRule(a.ruleByTag("r1")) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			open(a)
			tt := tester(a)
			for _, label := range []string{"Rule name", "Rule name input"} {
				if _, ok := tt.Find(label); ok {
					t.Fatalf("the editor has %q", label)
				}
			}
			if tt.HasText("RULE NAME") {
				t.Fatalf("the editor asks for a name: %q", tt.Texts())
			}
		})
	}
}

// The Rule page is titled as the row is, and says the name commands take under it.
func TestRulePageShowsWhatTheRuleMatchesAndItsName(t *testing.T) {
	a := newTestApp(ukServers())
	r := &pb.RoutingRule{RuleTag: "claude-code-armenia", RuleJson: `{"domain":["domain:claude.ai","domain:anthropic.com"]}`, Target: "direct"}
	a.rules.rules = append(a.rules.rules, r)
	a.openRule(r)
	tt := tester(a)
	for _, text := range []string{ltr("claude.ai +1"), "CLI name", "claude-code-armenia"} {
		if !tt.HasText(text) {
			t.Errorf("the page lacks %q: %q", text, tt.Texts())
		}
	}
	// Xray JSON can match things that make no title; then the name is all there is.
	odd := &pb.RoutingRule{RuleTag: "only-attrs", RuleJson: `{"attrs":{":method":"GET"}}`, Target: "direct"}
	a.rules.rules = append(a.rules.rules, odd)
	a.openRule(odd)
	tt = tester(a)
	if !tt.HasText(ltr("only-attrs")) || tt.HasText("CLI name") {
		t.Errorf("a rule with nothing to title it: %q", tt.Texts())
	}
}

func TestRulesAreTitledByWhatTheyMatch(t *testing.T) {
	for _, tc := range []struct{ match, title, summary string }{
		{`{"network":"udp"}`, "UDP", ""},
		{`{"network":"tcp,udp"}`, "TCP/UDP", ""},
		{`{"protocol":["bittorrent"]}`, "BitTorrent", ""},
		{`{"protocol":["quic"],"network":"udp"}`, "QUIC", "UDP"},
		{`{"source":["192.168.1.0/24","10.0.0.1"],"network":"udp"}`, "From 192.168.1.0/24 +1", "UDP"},
		{`{"sourcePort":"5000"}`, "From port 5000", ""},
		{`{"port":"443","protocol":["tls"]}`, "443", ""},
	} {
		got := ruleInfo(&pb.RoutingRule{RuleTag: "lab", RuleJson: tc.match})
		if got.title != tc.title || got.summary != tc.summary {
			t.Errorf("%s is titled %q · %q, want %q · %q", tc.match, got.title, got.summary, tc.title, tc.summary)
		}
	}
}
