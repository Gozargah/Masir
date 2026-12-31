package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// provider serves subscriptions by path: the names of their servers.
type provider struct {
	*httptest.Server
	mu    sync.Mutex
	subs  map[string][]string
	asked int
	// asking is called for each request before it is answered.
	asking func()
}

func newProvider(t *testing.T) *provider {
	p := &provider{subs: map[string][]string{"/one-token": {"Berlin", "Paris"}, "/two-token": {"Oslo", "Rome"}}}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked++
		if p.asking != nil {
			p.asking()
		}
		names, ok := p.subs[r.URL.Path]
		if !ok {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		var outs []string
		for _, n := range names {
			name, host, ok := strings.Cut(n, "@") // two of one name need hosts of their own
			if !ok {
				host = strings.ToLower(n)
			}
			outs = append(outs, named(name, host+".example.com"))
		}
		_, _ = w.Write([]byte("[" + strings.Join(outs, ",") + "]"))
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *provider) set(path string, names ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.subs[path] = names; names == nil {
		delete(p.subs, path)
	}
}

func (p *provider) requests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

func named(name, host string) string {
	return strings.Replace(trojan(host), `{"protocol"`, fmt.Sprintf(`{"tag":%q,"protocol"`, name), 1)
}

// setupDoc has something in every section, and each kind of reference and rule.
func setupDoc(t *testing.T, p *provider) string {
	return strings.NewReplacer("URL", p.URL, "PORT1", fmt.Sprint(freePort(t)), "PORT2", fmt.Sprint(freePort(t)),
		"HOME", named("Home", "home.example.com"), "LAB", named("Lab", "lab.example.com")).Replace(`{
  "version": 1,
  "settings": {"mixedPort": PORT1, "dnsServers": ["9.9.9.9"], "routingMode": "direct", "analytics": false, "subInterval": 60},
  "subscriptions": [
    {"name": "One", "url": "URL/one-token", "interval": 360},
    {"name": "Two", "url": "URL/two-token"}
  ],
  "servers": [{"name": "Home", "config": HOME}, {"name": "Lab", "config": LAB}],
  "outbounds": [{"tag": "exit", "config": {"protocol": "freedom", "settings": {}}}],
  "inbounds": [{"tag": "extra", "config": {"listen": "127.0.0.1", "port": PORT2, "protocol": "socks", "settings": {}}}],
  "rules": [
    {"name": "ads", "match": {"domain": ["ads.example"]}, "target": "block"},
    {"name": "berlin", "match": {"domain": ["b.example"], "port": "443"}, "via": {"subscription": "One", "server": "Berlin"}, "ifMissing": "proxy"},
    {"name": "home", "match": {"ip": ["10.1.0.0/16"]}, "via": {"server": "Home"}},
    {"name": "off", "match": {"network": "udp"}, "target": "block", "disabled": true, "disabledReason": "testing"},
    {"name": "custom", "match": {"domain": ["c.example"]}, "target": "outbound:exit"}
  ],
  "active": {"subscription": "Two", "server": "Rome"}
}`)
}

type setupOption func(*pb.ApplySetupRequest)

func dryRun(r *pb.ApplySetupRequest) { r.DryRun = true }
func prune(r *pb.ApplySetupRequest)  { r.Prune = true }

func tryApply(s *Server, doc string, options ...setupOption) (*pb.ApplySetupResponse, error) {
	req := &pb.ApplySetupRequest{Setup: []byte(doc)}
	for _, o := range options {
		o(req)
	}
	return s.ApplySetup(context.Background(), req)
}

func apply(t *testing.T, s *Server, doc string, options ...setupOption) *pb.ApplySetupResponse {
	t.Helper()
	res, err := tryApply(s, doc, options...)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, strings.Join(setupProblems(err), "\n"))
	}
	return res
}

func lines(changes []*pb.SetupChange) string {
	var out []string
	for _, c := range changes {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s: %s", c.Op, c.Kind, c.Name, c.Detail)))
	}
	return strings.Join(out, "\n")
}

func setupProblems(err error) (out []string) {
	for _, d := range status.Convert(err).Details() {
		switch d := d.(type) {
		case *errdetails.ErrorInfo:
			out = append(out, d.Reason)
		case *errdetails.BadRequest:
			for _, v := range d.FieldViolations {
				out = append(out, v.Field+v.Description)
			}
		}
	}
	return out
}

func export(t *testing.T, s *Server) (doc string, notes []string) {
	t.Helper()
	f, notes, err := setupfile.Export(context.Background(), dialInProcess(t, s), false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), notes
}

// everything is what a failed apply may not touch: each saved file, and what runs.
func everything(t *testing.T, s *Server) map[string]string {
	t.Helper()
	out := map[string]string{"running": fmt.Sprint(s.xray.Running(), s.idle.Load(), s.running, s.draft == nil), "config": string(s.config)}
	st := statusOf(t, s)
	out["status"] = fmt.Sprint(st.Settings, st.ActiveConfigId, st.LastError, st.RuleProblems)
	err := filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".log") {
			return err
		}
		raw, err := os.ReadFile(path)
		rel, _ := filepath.Rel(s.dir, path)
		out[rel] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(t *testing.T, before, after map[string]string) {
	t.Helper()
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed:\n%s\nwas:\n%s", k, after[k], v)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s is new", k)
		}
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

// subscriptions lists the providers' ones.
func subscriptions(t *testing.T, s *Server) []*subs.Subscription {
	t.Helper()
	d, err := s.subs.Draft()
	if err != nil {
		t.Fatal(err)
	}
	return d.Subscriptions()
}

func TestASetupSurvivesTheTripToAnotherMachine(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	first, second := newTestServer(t), newTestServer(t)
	apply(t, first, doc)
	exported, notes := export(t, first)
	if len(notes) > 0 {
		t.Errorf("notes: %q", notes)
	}
	apply(t, second, exported)
	if again, _ := export(t, second); again != exported {
		t.Fatalf("the second machine exports something else:\n%s\nwant:\n%s", again, exported)
	}
	if got := ruleOrder(t, second); got != "ads berlin home off custom" {
		t.Errorf("rules in order: %s", got)
	}
	if off := second.state.Rules[3]; !off.Disabled || off.DisabledReason != "testing" {
		t.Errorf("the rule that is off: %+v", off)
	}
	if second.state.Settings.Power || second.xray.Running() {
		t.Error("applying a setup connected")
	}

	// What is saved is what a restart loads.
	st, err := store.Load(second.dir)
	if err != nil || !store.RulesEqual(st.Rules, second.state.Rules) || st.Settings.ProxyPort != second.state.Settings.ProxyPort {
		t.Errorf("saved: %+v, %v", st, err)
	}
	m, err := subs.NewManager(filepath.Join(second.dir, "subscriptions"), filepath.Join(second.dir, "active.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := m.Active(); err != nil || a.Name != "Rome" {
		t.Errorf("active: %+v, %v", a, err)
	}

	// It runs, and goes where the file says.
	on(t, second)
	if got := route(t, second, "ads.example"); got != "block" {
		t.Errorf("ads go to %s", got)
	}
}

func TestApplyingTwiceChangesNothing(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	s := newTestServer(t)
	apply(t, s, doc)
	exported, _ := export(t, s)
	before, asked := everything(t, s), p.requests()
	for _, doc := range []string{doc, exported} {
		for _, o := range [][]setupOption{nil, {prune}, {dryRun}} {
			if res := apply(t, s, doc, o...); len(res.Changes)+len(res.NotInSetup) > 0 {
				t.Errorf("changes:\n%s\nleft alone:\n%s", lines(res.Changes), lines(res.NotInSetup))
			}
		}
	}
	same(t, before, everything(t, s))
	if p.requests() != asked {
		t.Error("a setup that is in place needed the network")
	}
}

func TestAShareLinkIsRecognizedNextTime(t *testing.T) {
	s := newTestServer(t)
	doc := `{"version":1,"servers":[{"name":"Linked","link":"trojan://pw@link.example:443?security=tls&sni=link.example#Other%20name"}]}`
	apply(t, s, doc)
	if own := s.state; len(own.Rules) != 0 {
		t.Fatal("a rule from nowhere")
	}
	if res := apply(t, s, doc); len(res.Changes) > 0 {
		t.Errorf("a second time:\n%s", lines(res.Changes))
	}
}

func TestADryRunTellsWhatApplyingDoes(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	s := newTestServer(t)
	on(t, s)
	before := everything(t, s)
	planned := lines(apply(t, s, doc, dryRun).Changes)
	same(t, before, everything(t, s))
	contains(t, planned, "add subscription One: 127.0.0.1, refreshed every 6h", "add server Home", "change setting dnsServers: 1.1.1.1, 8.8.8.8 → 9.9.9.9",
		"add rule ads: goes to block", `add rule berlin: goes to "Berlin" of "One"; uses the active proxy if it disappears`,
		`add rule home: goes to "Home" of your own servers; blocked if it disappears`, "add rule off: goes to block; off", `change active server : "Rome" of "Two"`)
	if strings.Contains(planned, "token") || strings.Contains(planned, "password") {
		t.Errorf("it shows a secret:\n%s", planned)
	}
	if done := lines(apply(t, s, doc).Changes); done != planned {
		t.Errorf("it did:\n%s\nthe dry run said:\n%s", done, planned)
	}
}

func TestWhatTheFileChanges(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	s := newTestServer(t)
	apply(t, s, doc)
	home := s.state.Rules[2].Target.ConfigID
	doc = strings.NewReplacer(
		`"subInterval": 60`, `"subInterval": 90`,
		`"name": "One"`, `"name": "Uno"`, `, "interval": 360`, ``, `"subscription": "One"`, `"subscription": "Uno"`,
		`home.example.com`, `moved.example.com`,
		`["ads.example"]`, `["ads.example","more.example"]`,
		`"target": "block", "disabled": true, "disabledReason": "testing"`, `"target": "direct"`,
		`"server": "Rome"`, `"server": "Oslo"`,
	).Replace(doc)
	got := lines(apply(t, s, doc).Changes)
	want := strings.Join([]string{
		`change subscription One: renamed to "Uno", refreshed as the subInterval setting says`,
		`change server Home: new settings`,
		`change rule ads: matches domain +more.example`,
		`change rule off: goes to direct; turned on`,
		`change active server : "Rome" of "Two" → "Oslo" of "Two"`,
		`change setting subInterval: 60 → 90`,
	}, "\n")
	if got != want {
		t.Errorf("changes:\n%s\nwant:\n%s", got, want)
	}
	if s.state.Rules[2].Target.ConfigID != home {
		t.Error("changing a server gave it a new id")
	}
	if c, ok := s.resolveTarget(s.state.Rules[2].Target); !ok || !strings.Contains(string(c.Outbound), "moved.example.com") {
		t.Errorf("the rule goes to %s", c.Outbound)
	}

	// A new address under the same name is the same subscription, and its rules follow.
	all := subscriptions(t, s)
	p.set("/new-token", "Berlin", "Madrid")
	doc = strings.ReplaceAll(doc, "one-token", "new-token")
	if got := lines(apply(t, s, doc).Changes); got != `change subscription Uno: a new address at 127.0.0.1` {
		t.Errorf("a new address:\n%s", got)
	}
	now := subscriptions(t, s)
	if len(now) != len(all) || now[0].ID != all[0].ID || !strings.HasSuffix(now[0].URL, "/new-token") {
		t.Errorf("%d subscriptions, the first at %s", len(now), now[0].URL)
	}
}

func TestWhatTheFileDoesntHave(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	small := strings.ReplaceAll(`{"version":1,"settings":{},"subscriptions":[{"name":"Two","url":"URL/two-token"}],"servers":[],"outbounds":[],"inbounds":[],
		"rules":[{"name":"custom","match":{"domain":["c.example"]},"target":"direct"}],"active":{"subscription":"Two","server":"Rome"}}`, "URL", p.URL)
	s := newTestServer(t)
	apply(t, s, doc)
	res := apply(t, s, small)
	if got := ruleOrder(t, s); got != "custom ads berlin home off" {
		t.Errorf("rules in order: %s", got)
	}
	contains(t, lines(res.Changes), "change rule custom: goes to direct", "change rule custom: moved to position 1")
	contains(t, lines(res.NotInSetup), "subscription One", "server Lab", "outbound exit", "inbound extra", "rule ads", "setting mixedPort")
	if len(s.state.Outbounds) != 1 || len(s.state.Inbounds) != 1 {
		t.Error("something was removed without prune")
	}

	// A section that isn't there says nothing about its subject.
	if got := lines(apply(t, s, `{"version":1,"inbounds":[]}`, prune).Changes); got != "remove inbound extra:" {
		t.Errorf("only inbounds:\n%s", got)
	}

	s = newTestServer(t)
	apply(t, s, doc)
	res = apply(t, s, `{"version":1,"outbounds":[]}`, prune)
	if got := lines(res.NotInSetup); len(res.Changes) > 0 || !strings.Contains(got, `outbound exit: the rule "custom" uses it`) {
		t.Errorf("an outbound in use:\n%s\n%s", lines(res.Changes), got)
	}

	res = apply(t, s, small, prune)
	contains(t, lines(res.Changes), "remove rule ads", "remove subscription One", "remove server Lab", "remove outbound exit", "remove inbound extra", "→ 7890")
	contains(t, lines(res.NotInSetup), "setting analytics: off")
	all := subscriptions(t, s)
	if len(all) != 1 || len(s.state.Outbounds)+len(s.state.Inbounds) != 0 || ruleOrder(t, s) != "custom" || s.state.Settings.Analytics {
		t.Errorf("left: %+v, %d subscriptions", s.state, len(all))
	}
	if res := apply(t, s, small, prune); len(res.Changes) > 0 {
		t.Errorf("a second time:\n%s", lines(res.Changes))
	}
}

// A new rule pushes the others down, and that isn't a move of theirs.
func TestAddingARuleFirstIsOneChange(t *testing.T) {
	s := newTestServer(t)
	doc := func(names ...string) string {
		var rules []string
		for _, n := range names {
			rules = append(rules, fmt.Sprintf(`{"name":%q,"match":{"domain":["%s.example"]},"target":"block"}`, n, n))
		}
		return `{"version":1,"rules":[` + strings.Join(rules, ",") + `]}`
	}
	apply(t, s, doc("a", "b"))
	for _, tc := range []struct {
		doc, want, order string
	}{
		{doc("new", "a", "b"), "add rule new: goes to block", "new a b"},
		{doc("last"), "add rule last: goes to block", "last new a b"}, // the others stay after it
		{doc("last", "x", "a", "new", "b"), "add rule x: goes to block\nchange rule new: moved to position 4", "last x a new b"},
	} {
		if got := lines(apply(t, s, tc.doc).Changes); got != tc.want {
			t.Errorf("changes:\n%s\nwant:\n%s", got, tc.want)
		}
		if got := ruleOrder(t, s); got != tc.order {
			t.Errorf("rules in order: %s, want %s", got, tc.order)
		}
	}
}

func TestAFileThatCantBeAppliedChangesNothing(t *testing.T) {
	rule := func(r string) string { return `{"version":1,"rules":[` + r + `]}` }
	s := newTestServer(t)
	s.state.Settings.Fallback = store.FallbackDirect
	before := everything(t, s)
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
		"an unknown field":             {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/secret-token","Interval":5}],"rulez":[]}`, []string{`subscriptions[0].Interval isn't a field`, `did you mean "interval"`, "rulez"}},
		"a field twice":                {`{"version":1,"rules":[],"rules":[]}`, []string{"rules is there twice"}},
		"a wrong type":                 {`{"version":1,"rules":{}}`, []string{"rules has the wrong type: object"}},
		"a null section":               {`{"version":1,"rules":null,"settings":null}`, []string{"rules is null", "settings is null"}},
		"a bad matcher":                {rule(`{"name":"a","match":{"port":"abc"},"target":"direct"}`), []string{`Rule "a"`}},
		"a missing geosite":            {rule(`{"name":"a","match":{"domain":["geosite:netflix"]},"target":"direct"}`), []string{`Rule "a"`, "geosite"}},
		"no match":                     {rule(`{"name":"a","target":"direct"}`), []string{`Rule "a": it has no match`}},
		"an outbound inside the match": {rule(`{"name":"a","match":{"port":"1","outboundTag":"x"},"target":"direct"}`), []string{"outboundTag"}},
		"two targets":                  {rule(`{"name":"a","match":{"port":"1"},"target":"direct","via":{"server":"x"}}`), []string{"not both"}},
		"a machine's own id":           {rule(`{"name":"a","match":{"port":"1"},"target":"config:a/b"}`), []string{"Name the server in via"}},
		"a bad target":                 {rule(`{"name":"a","match":{"port":"1"},"target":"nowhere"}`), []string{"target is proxy, direct, block or outbound:<tag>"}},
		"a missing outbound":           {rule(`{"name":"a","match":{"port":"1"},"target":"outbound:nope"}`), []string{`target outbound "nope": not found`}},
		"a reserved name":              {rule(`{"name":"masir-a","match":{"port":"1"},"target":"direct"}`), []string{"reserved"}},
		"a rule twice":                 {rule(`{"name":"a","match":{"port":"1"},"target":"direct"},{"name":"a","match":{"port":"2"},"target":"direct"}`), []string{"there twice"}},
		"ifMissing for nothing":        {rule(`{"name":"a","match":{"port":"1"},"target":"direct","ifMissing":"block"}`), []string{"ifMissing"}},
		"an unknown subscription":      {rule(`{"name":"a","match":{"port":"1"},"via":{"subscription":"Won","server":"Berlin"}}`), []string{`no subscription is called "Won"`}},
		"an unknown server":            {`{"version":1,"active":{"server":"Nope"}}`, []string{`no server of your own called "Nope"`}},
		"an unknown setting":           {`{"version":1,"settings":{"mixedProt":1}}`, []string{`no setting called "mixedProt"`}},
		"a setting in another case":    {`{"version":1,"settings":{"mixedport":1}}`, []string{`as "mixedPort"`}},
		"a bad setting":                {`{"version":1,"settings":{"mixedPort":70000,"allowLan":"maybe","dohDns":"http://a"}}`, []string{"mixedPort", "allowLan", "dohDns"}},
		"proxy without a server":       {`{"version":1,"settings":{"routingMode":"proxy"}}`, []string{"routingMode", "active"}},
		"an address twice":             {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/secret-token"},{"name":"B","url":" https://one.example/secret-token"}]}`, []string{"same url"}},
		"a bad interval":               {`{"version":1,"subscriptions":[{"name":"A","url":"https://one.example/secret-token","interval":1}]}`, []string{"interval"}},
		"a bad address":                {`{"version":1,"subscriptions":[{"name":"A","url":"ftp://one.example/secret-token"}]}`, []string{"http://"}},
		"a bad server":                 {`{"version":1,"servers":[{"name":"X","link":"vless://nonsense"}]}`, []string{`Server "X"`}},
		"two servers in one":           {`{"version":1,"servers":[{"name":"X","config":{"outbounds":[` + named("a", "a.example") + `,` + named("b", "b.example") + `]}}]}`, []string{"one server, not 2"}},
		"a bad outbound":               {`{"version":1,"outbounds":[{"tag":"direct","config":{"protocol":"freedom"}}]}`, []string{"reserved"}},
		"a bad inbound":                {`{"version":1,"inbounds":[{"tag":"x","config":{"protocol":"nope"}}]}`, []string{`Inbound "x"`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tryApply(s, tc.doc)
			problems := strings.Join(setupProblems(err), "\n")
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("got %v", err)
			}
			contains(t, problems, append(tc.want, "SETUP_INVALID")...)
			if strings.Contains(problems, "secret-token") || strings.Contains(problems, "invalid argument") {
				t.Errorf("the problems are\n%s", problems)
			}
		})
	}
	same(t, before, everything(t, s))
}

// What is wrong with the file comes out before anything is downloaded.
func TestProblemsNeedNoNetwork(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	_, err := tryApply(s, strings.Replace(setupDoc(t, p), `"ads.example"`, `"geosite:nope"`, 1))
	if status.Code(err) != codes.InvalidArgument || p.requests() > 0 {
		t.Errorf("%v, after %d downloads", err, p.requests())
	}
}

func TestARedactedSetupIsRefused(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, strings.Replace(setupDoc(t, p), `"analytics": false`, `"dohDns": "https://dns.example/my-account"`, 1))
	f, _, err := setupfile.Export(context.Background(), dialInProcess(t, s), false)
	if err != nil {
		t.Fatal(err)
	}
	f.Redact()
	raw, _ := f.Marshal()
	for _, secret := range []string{"token", "example.com", "my-account"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("a redacted setup has %q:\n%s", secret, raw)
		}
	}
	_, err = tryApply(s, string(raw))
	contains(t, strings.Join(setupProblems(err), "\n"), `Subscription "One": its secret was left out`, `Server "Home": its secret`,
		`Outbound "exit": its secret`, `Inbound "extra": its secret`, "settings.dohDns: its secret")
}

// The address of a DNS server can name an account, and what apply prints ends up in the logs
// of a CI.
func TestADNSServersAddressIsntShown(t *testing.T) {
	s := newTestServer(t)
	doc := func(address string) string {
		return fmt.Sprintf(`{"version":1,"settings":{"mixedPort":%d,"dohDns":%q}}`, s.state.Settings.ProxyPort, address)
	}
	none := fmt.Sprintf(`{"version":1,"settings":{"mixedPort":%d}}`, s.state.Settings.ProxyPort)
	for _, tc := range []struct {
		doc     string
		options []setupOption
		want    string // of the changes, and then of what isn't in the file
	}{
		{doc("https://dns.example/my-account"), nil, "change setting dohDns: https://1.1.1.1/dns-query → dns.example"},
		{none, nil, "setting dohDns: dns.example"},
		{doc("https://dns.example/my-account-2"), nil, "change setting dohDns: a new address at dns.example"},
		{doc("https://me:my-account@other.example/my-account"), nil, "change setting dohDns: dns.example → other.example"},
		{none, []setupOption{prune}, "change setting dohDns: other.example → https://1.1.1.1/dns-query"},
	} {
		res := apply(t, s, tc.doc, tc.options...)
		if got := strings.TrimSpace(lines(res.Changes) + lines(res.NotInSetup)); got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

// The heart of it: whatever step fails, and however late, what is saved and what runs are
// exactly as before.
func TestAFailureChangesNothing(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenPort := taken.Addr().(*net.TCPAddr).Port

	for name, tc := range map[string]struct {
		edit  func(s *Server, p *provider, doc string) string
		code  codes.Code
		wants string
	}{
		"an inbound's port that is taken": {func(s *Server, p *provider, doc string) string {
			return strings.Replace(doc, `"inbounds": [`, fmt.Sprintf(`"inbounds": [{"tag": "clash", "config": {"listen": "127.0.0.1", "port": %d, "protocol": "socks"}}, `, takenPort), 1)
		}, codes.FailedPrecondition, "clash"},
		"a subscription that doesn't answer": {func(s *Server, p *provider, doc string) string {
			p.set("/two-token")
			return doc
		}, codes.Unavailable, "Two"},
		"a server its subscription doesn't have": {func(s *Server, p *provider, doc string) string {
			p.set("/one-token", "Paris")
			return doc
		}, codes.InvalidArgument, `no server called "Berlin"`},
		"files that can't be saved": {func(s *Server, p *provider, doc string) string {
			// A folder with something in it is where a file has to go.
			if err := os.MkdirAll(filepath.Join(s.dir, "outbounds.json", "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			return doc
		}, codes.Internal, "save state"},
	} {
		for _, running := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, running %v", name, running), func(t *testing.T) {
				p := newProvider(t)
				s := newTestServer(t)
				_, _ = addSub(t, s, "Main")
				on(t, s)
				if !running {
					if _, err := s.SetPower(context.Background(), &pb.SetPowerRequest{}); err != nil {
						t.Fatal(err)
					}
				}
				if !running && name == "an inbound's port that is taken" {
					t.Skip("nothing binds a port while masir is off")
				}
				doc := tc.edit(s, p, setupDoc(t, p))
				before := everything(t, s)
				_, err := tryApply(s, doc)
				if status.Code(err) != tc.code {
					t.Fatalf("got %v, want %v", err, tc.code)
				}
				contains(t, err.Error()+strings.Join(setupProblems(err), "\n"), tc.wants)
				after := everything(t, s)
				if tc.wants == "save state" { // the runtime was rolled back, which renders it again
					delete(before, "status")
					delete(after, "status")
				}
				same(t, before, after)
				if running && !listening(uint32(s.state.Settings.ProxyPort)) {
					t.Error("the old proxy isn't up")
				}
			})
		}
	}
}

func TestAPortTheProxyCantHaveChangesNothing(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	addSub(t, s, "Main")
	on(t, s)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	doc := setupDoc(t, p)
	var f setupfile.File
	if err := json.Unmarshal([]byte(doc), &f); err != nil {
		t.Fatal(err)
	}
	inbound := func(port int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, port))
	}
	old := s.state.Settings.ProxyPort
	before := everything(t, s)
	for name, set := range map[string]func(){
		"taken by another program": func() {
			f.Settings["mixedPort"] = json.RawMessage(fmt.Sprint(taken.Addr().(*net.TCPAddr).Port))
		},
		"used twice, one of them now": func() {
			f.Settings["mixedPort"] = json.RawMessage(fmt.Sprint(old))
			f.Inbounds = []setupfile.Item{{Tag: "clash", Config: inbound(old)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			set()
			raw, _ := f.Marshal()
			for _, o := range [][]setupOption{{dryRun}, nil} { // a dry run says it too
				if _, err := tryApply(s, string(raw), o...); status.Code(err) != codes.FailedPrecondition {
					t.Fatalf("got %v", err)
				}
			}
			same(t, before, everything(t, s))
			if !listening(uint32(old)) {
				t.Error("the old proxy isn't up")
			}
		})
	}
}

// Xray itself can refuse what every check let through. Two inbounds that want one UDP port
// are such a case: only binding it shows.
func TestWhatXrayRefusesChangesNothing(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	addSub(t, s, "Main")
	on(t, s)
	busy, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	doc := strings.Replace(setupDoc(t, p), `"inbounds": [`, fmt.Sprintf(
		`"inbounds": [{"tag": "clash", "config": {"listen": "127.0.0.1", "port": %d, "protocol": "dokodemo-door", "settings": {"address": "1.1.1.1", "port": 53, "network": "udp"}}}, `,
		busy.LocalAddr().(*net.UDPAddr).Port), 1)
	before := everything(t, s)
	_, err = tryApply(s, doc)
	if err == nil || status.Code(err) == codes.InvalidArgument {
		t.Fatalf("got %v, want Xray's refusal", err)
	}
	busyPort := "address already in use"
	if runtime.GOOS == "windows" {
		busyPort = "Only one usage of each socket address"
	}
	contains(t, err.Error(), busyPort)
	same(t, before, everything(t, s))
	if !s.xray.Running() || !listening(uint32(s.state.Settings.ProxyPort)) {
		t.Error("the old proxy isn't up")
	}
	if got := route(t, s, "ads.example"); got == "block" {
		t.Error("a rule of the refused setup runs")
	}
}

// Its last step is saving. When that fails with some of the files replaced, they come back.
func TestASaveThatFailsHalfwayIsUndone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a folder's mode doesn't stop a write there")
	}
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	p := newProvider(t)
	s := newTestServer(t)
	addSub(t, s, "Main")
	on(t, s)
	doc := setupDoc(t, p)
	before := everything(t, s)
	dir := filepath.Join(s.dir, "subscriptions")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := tryApply(s, doc)
	_ = os.Chmod(dir, 0o700)
	if status.Code(err) != codes.Internal {
		t.Fatalf("got %v", err)
	}
	same(t, before, everything(t, s))
	// And it goes in once the cause is gone.
	apply(t, s, doc)
}

func TestADaemonThatDiedWhileSavingUndoesIt(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(dir, store.State{Settings: store.DefaultSettings()}); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	journal, _ := json.Marshal(map[string]any{"files": map[string]any{"settings.json": old, "inbounds.json": nil}})
	for name, data := range map[string][]byte{setupJournal: journal, "settings.json": []byte(strings.Replace(string(old), "7890", "7999", 1)), "inbounds.json": []byte(`[{"tag":"half"}]`),
		".outbounds.json-0123456789ab": nil, ".apply-undo.json-0123456789ab": nil, ".xray.json-0123456789ab": nil, ".other.json-0123456789ab": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	xc := xray.New("")
	t.Cleanup(func() { _ = xc.Close() })
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	boot(t.Context(), t, s, dir)
	if s.state.Settings.ProxyPort != 7890 || len(s.state.Inbounds) != 0 {
		t.Errorf("it started with half a setup: %+v", s.state)
	}
	if _, err := os.Stat(filepath.Join(dir, setupJournal)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the journal is still there: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*-0123456789ab")); len(left) != 1 || filepath.Base(left[0]) != ".other.json-0123456789ab" {
		t.Errorf("only its own temporary files are the daemon's to delete, but these are left: %q", left)
	}
}

// Any failed download ends it, and every one is named.
func TestEveryFailedDownloadIsNamed(t *testing.T) {
	p := newProvider(t)
	p.set("/one-token")
	p.set("/two-token")
	s := newTestServer(t)
	for _, o := range [][]setupOption{{dryRun}, nil} {
		_, err := tryApply(s, setupDoc(t, p), o...)
		if got := setupProblems(err); status.Code(err) != codes.Unavailable || len(got) != 3 || got[0] != "SETUP_FETCH_FAILED" ||
			!strings.HasPrefix(got[1], "One") || !strings.HasPrefix(got[2], "Two") || strings.Contains(status.Convert(err).Message(), "token") {
			t.Errorf("%v: %q", err, got)
		}
	}
}

// A provider may have added the server since the last refresh, so it is asked once.
func TestAServerItsSubscriptionDoesntHaveYet(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, setupDoc(t, p))
	pick := `{"version":1,"active":{"subscription":"One","server":"Madrid"}}`

	before, asked := everything(t, s), p.requests()
	_, err := tryApply(s, pick)
	if status.Code(err) != codes.InvalidArgument || p.requests() != asked+1 {
		t.Errorf("%v, after %d downloads", err, p.requests()-asked)
	}
	contains(t, strings.Join(setupProblems(err), "\n"), `Active server: the subscription "One" has no server called "Madrid"`)
	same(t, before, everything(t, s))

	p.set("/one-token", "Berlin", "Madrid")
	contains(t, lines(apply(t, s, pick).Changes), "change subscription One: refreshed, to find a server the file names", `"Madrid" of "One"`)
	if a, _ := s.subs.Active(); a.Name != "Madrid" {
		t.Errorf("active: %+v", a)
	}
}

func TestServersWithOneName(t *testing.T) {
	s := newTestServer(t)
	doc := func(ref string) string {
		return `{"version":1,"servers":[{"name":"Twin","config":` + named("a", "a.example") + `},{"name":"Twin","config":` + named("b", "b.example") + `}],"active":` + ref + `}`
	}
	_, err := tryApply(s, doc(`{"server":"Twin"}`))
	contains(t, strings.Join(setupProblems(err), "\n"), `2 servers are called "Twin"; add a number`)
	_, err = tryApply(s, doc(`{"server":"Twin","number":3}`))
	contains(t, strings.Join(setupProblems(err), "\n"), `there is no number 3, only 2 servers called "Twin"`)
	apply(t, s, doc(`{"server":"Twin","number":2}`))
	if a, _ := s.subs.Active(); !strings.Contains(string(a.Outbound), "b.example") {
		t.Errorf("active: %s", a.Outbound)
	}
	exported, _ := export(t, s)
	contains(t, exported, `"number": 2`)
	if res := apply(t, s, exported); len(res.Changes) > 0 {
		t.Errorf("again:\n%s", lines(res.Changes))
	}
}

// The order a person gives a provider's servers is of this machine. Counting servers of one
// name in it would mean another server wherever the file is applied, and saving it as the
// provider's would lose the provider's.
func TestReorderedServersInASetup(t *testing.T) {
	p := newProvider(t)
	p.set("/one-token", "Same@a", "Berlin", "Same@b")
	doc := func(name string) string {
		return fmt.Sprintf(`{"version":1,"subscriptions":[{"name":"Two","url":"%[1]s/two-token"},{"name":%[2]q,"url":"%[1]s/one-token"}],
			"active":{"subscription":%[2]q,"server":"Same","number":2}}`, p.URL, name)
	}
	selected := func(s *Server) string {
		a, _ := s.subs.Active()
		return string(a.Outbound)
	}
	ctx := context.Background()
	s := newTestServer(t)
	apply(t, s, doc("One"))
	one := subscriptions(t, s)[1]
	if _, err := s.MoveConfigs(ctx, &pb.MoveConfigsRequest{SubscriptionId: one.ID, ConfigIds: []string{one.Configs[2].ID}, BeforeConfigId: one.Configs[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveSubscriptions(ctx, &pb.MoveSubscriptionsRequest{Ids: []string{one.ID}, BeforeId: subscriptions(t, s)[0].ID}); err != nil {
		t.Fatal(err)
	}

	exported, _ := export(t, s)
	contains(t, exported, `"number": 2`)
	if strings.Index(exported, `"One"`) > strings.Index(exported, `"Two"`) {
		t.Errorf("the subscriptions aren't in the person's order:\n%s", exported)
	}
	if res := apply(t, s, exported); len(res.Changes) > 0 {
		t.Errorf("again:\n%s", lines(res.Changes))
	}
	other := newTestServer(t)
	apply(t, other, exported)
	if got := selected(other); !strings.Contains(got, `"b.example.com"`) || got != selected(s) {
		t.Errorf("another machine selected %s, here it is %s", got, selected(s))
	}
	if got := subscriptions(t, other); got[0].Name != "One" || got[1].Name != "Two" {
		t.Errorf("another machine lists %s before %s", got[0].Name, got[1].Name)
	}

	// Renaming it saves the subscription, whose servers stay as the provider has them.
	apply(t, s, doc("Uno"))
	order, custom := configOrder(t, s, one.ID)
	if order != "Same Same Berlin" || !custom {
		t.Errorf("after a rename: %s, custom %v", order, custom)
	}
	if _, err := s.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: one.ID}); err != nil {
		t.Fatal(err)
	}
	if order, _ := configOrder(t, s, one.ID); order != "Same Berlin Same" || !strings.Contains(selected(s), `"b.example.com"`) {
		t.Errorf("the provider's order became %s, with %s", order, selected(s))
	}
}

// As with one that is added by hand: without a saved place it would come back last after its
// file couldn't be read for a while.
func TestASetupsSubscriptionsGetTheirPlace(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, setupDoc(t, p))
	raw, err := os.ReadFile(filepath.Join(s.dir, "subscriptions", "order.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range subscriptions(t, s) {
		contains(t, string(raw), sub.ID)
	}
}

// What a setup removes leaves no order behind for whatever comes in its place.
func TestARemovedSubscriptionLeavesNoOrder(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, setupDoc(t, p))
	one := subscriptions(t, s)[0]
	if _, err := s.MoveConfigs(context.Background(), &pb.MoveConfigsRequest{SubscriptionId: one.ID, ConfigIds: []string{one.Configs[0].ID}}); err != nil {
		t.Fatal(err)
	}
	apply(t, s, `{"version":1,"subscriptions":[],"servers":[],"rules":[]}`, prune)
	raw, err := os.ReadFile(filepath.Join(s.dir, "subscriptions", "order.json"))
	if err != nil || strings.Contains(string(raw), one.ID) {
		t.Errorf("the order still has it: %s %v", raw, err)
	}
}

// On the machine it comes from, a file applies without a change even when a rule there lost
// its server.
func TestARuleThatLostItsServer(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	for name, lose := range map[string]func(*Server) error{
		"with its subscription": func(s *Server) error {
			_, err := s.RemoveSubscription(context.Background(), &pb.RemoveSubscriptionRequest{Id: subscriptions(t, s)[0].ID})
			return err
		},
		"one of the person's own": func(s *Server) error {
			_, err := s.RemoveLocalConfig(context.Background(), &pb.RemoveLocalConfigRequest{ConfigId: s.state.Rules[2].Target.ConfigID})
			return err
		},
		"the whole own list": func(s *Server) error {
			_, err := s.RemoveSubscription(context.Background(), &pb.RemoveSubscriptionRequest{Id: subs.LocalID})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			apply(t, s, doc)
			if err := lose(s); err != nil {
				t.Fatal(err)
			}
			doc, notes := export(t, s)
			if len(notes) != 1 || !strings.Contains(notes[0], "isn't there any more") {
				t.Errorf("notes: %q", notes)
			}
			if res := apply(t, s, doc, prune); len(res.Changes) > 0 {
				t.Errorf("changes:\n%s", lines(res.Changes))
			}
		})
	}
}

// The names are those the file leaves: with the old one it would work here once, and nowhere
// else.
func TestAFileThatStillUsesAnOldNameIsRefused(t *testing.T) {
	p := newProvider(t)
	full := setupDoc(t, p)
	withActive := func(ref string) string {
		return strings.Replace(full, `"active": {"subscription": "Two", "server": "Rome"}`, `"active": `+ref, 1)
	}
	noRules := func(doc string) string { // so that only the active server names it
		head, rest, _ := strings.Cut(doc, `"rules": [`)
		_, tail, _ := strings.Cut(rest, "\n  ],")
		return head + `"rules": [],` + tail
	}
	const oneSub, homeServer = `{"name": "One", "url": "URL/one-token", "interval": 360},`, `{"name": "Home", "config": HOME}, `
	fill := strings.NewReplacer("URL", p.URL, "HOME", named("Home", "home.example.com"))
	for name, tc := range map[string]struct {
		active, old, new string // the edit, and what is active before it
		options          []setupOption
		want             string
	}{
		"a renamed subscription": {`{"subscription": "One", "server": "Berlin"}`, `"name": "One"`, `"name": "Uno"`, nil, `no subscription is called "One"`},
		"a renamed own server":   {`{"server": "Home"}`, `"name": "Home"`, `"name": "House"`, nil, `no server of your own called "Home"`},
		"a removed subscription": {`{"subscription": "One", "server": "Berlin"}`, fill.Replace(oneSub), ``, []setupOption{prune}, `no subscription is called "One"`},
		"a removed own server":   {`{"server": "Home"}`, fill.Replace(homeServer), ``, []setupOption{prune}, `no server of your own called "Home"`},
	} {
		for by, doc := range map[string]string{"Rule": full, "Active server": noRules(withActive(tc.active))} {
			t.Run(name+", "+by, func(t *testing.T) {
				edited := strings.Replace(doc, tc.old, tc.new, 1)
				if edited == doc {
					t.Fatal("the file wasn't edited")
				}
				s := newTestServer(t)
				apply(t, s, doc)
				before := everything(t, s)
				_, err := tryApply(s, edited, tc.options...)
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("got %v", err)
				}
				contains(t, strings.Join(setupProblems(err), "\n"), "SETUP_INVALID", by, tc.want)
				same(t, before, everything(t, s))
			})
		}
	}
}

// A rule may keep naming a server that was gone already, but by the names the file leaves.
func TestARuleThatLostItsServerInARenamedSubscription(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, setupDoc(t, p))
	p.set("/one-token", "Paris")
	if _, err := s.UpdateSubscription(context.Background(), &pb.UpdateSubscriptionRequest{Id: subscriptions(t, s)[0].ID}); err != nil {
		t.Fatal(err)
	}
	doc, _ := export(t, s)
	renamed := strings.Replace(doc, `"name": "One"`, `"name": "Uno"`, 1)
	before := everything(t, s)
	if _, err := tryApply(s, renamed); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a rule with the old name: %v", err)
	}
	same(t, before, everything(t, s))

	renamed = strings.Replace(renamed, `"subscription": "One"`, `"subscription": "Uno"`, 1)
	if got := lines(apply(t, s, renamed).Changes); got != `change subscription One: renamed to "Uno"` {
		t.Errorf("changes:\n%s", got)
	}
	if res := apply(t, s, renamed); len(res.Changes) > 0 {
		t.Errorf("a second time:\n%s", lines(res.Changes))
	}
}

func TestASelectionThatCantBeRead(t *testing.T) {
	p := newProvider(t)
	doc := setupDoc(t, p)
	s := newTestServer(t)
	apply(t, s, doc)
	path := filepath.Join(s.dir, "active.json")
	if err := os.WriteFile(path, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := subs.NewManager(filepath.Join(s.dir, "subscriptions"), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.subs = m
	if _, err := tryApply(s, `{"version":1,"settings":{"subInterval":77}}`); status.Code(err) != codes.InvalidArgument {
		t.Errorf("without active: %v", err)
	}
	apply(t, s, doc)
	if a, err := s.subs.Active(); err != nil || a.Name != "Rome" {
		t.Errorf("active: %+v, %v", a, err)
	}
	if raw, _ := os.ReadFile(path + ".bad"); string(raw) != "{damaged" {
		t.Errorf("the damaged one: %q", raw)
	}
}

func TestAlwaysOnProxyEndsIdle(t *testing.T) {
	s := newTestServer(t)
	s.idle.Store(true)
	doc := `{"version":1,"settings":{"alwaysOnProxy":true}}`
	apply(t, s, doc, dryRun)
	if !s.idle.Load() || s.xray.Running() {
		t.Error("a dry run started the proxy")
	}
	apply(t, s, doc)
	if s.idle.Load() || !s.xray.Running() {
		t.Error("the proxy isn't up")
	}
}

// A subscription refreshed while the setup is being applied isn't overwritten: the setup is
// planned again on top of it.
func TestARefreshInBetween(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	apply(t, s, setupDoc(t, p))
	draft, err := s.subs.Draft()
	if err != nil {
		t.Fatal(err)
	}
	one := draft.Subscriptions()[0]
	draft.Alter(one.ID, "Renamed", one.URL, one.CustomIntervalMinutes, nil)
	p.set("/one-token", "Berlin", "Madrid")
	if _, err := s.UpdateSubscription(context.Background(), &pb.UpdateSubscriptionRequest{Id: one.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.subs.Commit(draft, filepath.Join(s.dir, setupJournal), nil); !errors.Is(err, subs.ErrChanged) {
		t.Errorf("got %v", err)
	}
	if now := subscriptions(t, s); now[0].Name != "One" || len(now[0].Configs) != 2 || !slices.ContainsFunc(now[0].Configs, func(c subs.Config) bool { return c.Name == "Madrid" }) {
		t.Errorf("the refresh is lost: %s", now[0].Name)
	}
}

// `masir export` takes a server's document for the server.
func TestAnOwnServersDocumentMakesTheSameServerAgain(t *testing.T) {
	ctx := context.Background()
	first, second := newTestServer(t), newTestServer(t)
	for text, name := range map[string]string{
		"trojan://pw@link.example.com:443?security=tls&sni=link.example.com#Linked": "Linked",
		trojan("json.example.com"): "Json",
	} {
		added, err := first.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: text, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		c := added.Configs[0]
		doc, err := first.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: subs.LocalID, ConfigId: c.Id})
		if err != nil {
			t.Fatal(err)
		}
		again, err := second.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: doc.Json, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if got := again.Configs[0]; got.ContentId != c.ContentId || got.Name != name {
			t.Errorf("%s came back as %q with other settings: %s", name, got.Name, doc.Json)
		}
	}
}
