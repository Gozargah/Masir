package compose

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/stockxray"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	routingsession "github.com/xtls/xray-core/app/router/session"
	corenet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"
)

// stockXray builds the program everybody else runs, from the module as it was published.
// `make test` replaces that module with the patched copy through a workspace, so the build
// is outside of any: go.mod itself names the published one.
var stockXray = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "masir-stock-xray")
	if err != nil {
		return "", err
	}
	stockDir = dir
	path := filepath.Join(dir, "xray.exe") // the suffix hurts nowhere
	cmd := exec.Command("go", "build", "-o", path, "github.com/xtls/xray-core/main")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build the published Xray: %w\n%s", err, out)
	}
	return path, nil
})

var stockDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if stockDir != "" {
		_ = os.RemoveAll(stockDir)
	}
	os.Exit(code)
}

// running is the config as the daemon answers GetXrayConfig with it.
func running(t *testing.T, in Input) []byte {
	t.Helper()
	out, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	p, err := xray.ParseProfile(out.Config)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func export(t *testing.T, raw []byte, m stockxray.Machine) stockxray.Config {
	t.Helper()
	c, err := stockxray.Export(raw, m)
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	return c
}

// accepted has the published Xray read the config, as `xray run -test` does.
func accepted(t *testing.T, config []byte) {
	t.Helper()
	program, err := stockXray()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, config, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(program, "run", "-test", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("the published Xray refuses it: %v\n%s\n%s", err, out, config)
	}
}

func provider(t *testing.T, raw string) subs.Config {
	t.Helper()
	cs, err := subs.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return cs[0]
}

func server(tag, host string) string {
	return fmt.Sprintf(`{"tag":%q,"protocol":"vless","settings":{"address":%q,"port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls"}}`, tag, host)
}

const providerInbounds = `"inbounds":[{"tag":"socks","protocol":"socks"},{"tag":"http","protocol":"http"}]`

// addresses has every name the tests ask for: a lookup takes seconds to fail.
const addresses = `{"home.example":"192.0.2.10","blocked.example":"192.0.2.20","far.example":"198.51.100.1","late.example":"198.51.100.2",
	"public.example":"198.51.100.3","ads.example":"198.51.100.4","direct.example":"198.51.100.5","no.example":"198.51.100.6",
	"pinned.example":"198.51.100.7","mine.example":"198.51.100.8"}`

// routed is a provider whose rules, after the names it knows, go by address.
func routed(t *testing.T, name, strategy, last string) subs.Config {
	return provider(t, `{"remarks":"`+name+`",`+providerInbounds+`,
		"dns":{"hosts":`+addresses+`},
		"outbounds":[`+server("proxy", name+".example.com")+`,{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"},`+server("other", name+"2.example.com")+`],
		"routing":{"domainStrategy":"`+strategy+`","rules":[
			{"ruleTag":"ads","domain":["full:ads.example"],"outboundTag":"block"},
			{"ip":["192.0.2.0/28"],"outboundTag":"direct"},
			{"ip":["192.0.2.16/28"],"outboundTag":"block"},
			{"domain":["full:home.example","full:late.example"],"outboundTag":"other"},
			{"port":"8000-9000","network":"tcp","outboundTag":"other"}`+last+`]}}`)
}

type stockCase struct {
	name   string
	active *subs.Config
	pinned map[string]subs.Config // by config ID
	rules  []store.Rule
	direct bool // the routing mode
	on     []string
	tun    bool
	lan    bool
	custom string // a custom outbound
}

func (c stockCase) input(t *testing.T) Input {
	t.Helper()
	st := testState(t)
	st.Settings.RulesEnabled = true
	st.Settings.Fallback = store.FallbackProxy
	if c.direct {
		st.Settings.Fallback = store.FallbackDirect
	}
	st.Settings.AllowLAN = c.lan
	st.Rules = c.rules
	if c.custom != "" {
		st.Outbounds = []store.Item{{Tag: "proxy-mine", Config: json.RawMessage(c.custom)}}
	}
	in := Input{State: st, Proxy: true, Tun: c.tun, LogDir: "/var/log/masir", Resolve: func(target store.Target) (subs.Config, bool) {
		p, ok := c.pinned[target.ConfigID]
		return p, ok
	}}
	if c.tun {
		in.TunName = "utun99"
	}
	if c.active != nil {
		in.Active, in.ActiveProfile = c.active.Outbound, c.active.Profile
		in.ActiveID, in.ActiveSubscriptionID = "a1", "feed"
	}
	return in
}

func rule(tag, match string, target store.Target) store.Rule {
	return store.Rule{Tag: tag, Match: json.RawMessage(match), Target: target}
}

func pin(id string) store.Target {
	return store.Target{Kind: store.TargetConfig, SubscriptionID: "feed", ConfigID: id}
}

func stockCases(t *testing.T) []stockCase {
	t.Helper()
	single := subs.Config{ID: "one", Outbound: json.RawMessage(activeOut)}
	balanced := func(strategy, fallback, observer string) *subs.Config {
		c := provider(t, `{"remarks":"Fastest",`+providerInbounds+`,
			"outbounds":[`+server("node-a", "a.example.com")+`,`+server("node-b", "b.example.com")+`,{"tag":"direct","protocol":"freedom"}],
			"routing":{"rules":[{"domain":["full:home.example"],"outboundTag":"direct"},{"inboundTag":["socks","http"],"balancerTag":"pool"}],
				"balancers":[{"tag":"pool","selector":["node-"],"fallbackTag":"`+fallback+`","strategy":`+strategy+`}]}`+observer+`}`)
		return &c
	}
	leastPing := `{"type":"leastPing"}`
	ping := `,"observatory":{"subjectSelector":["node-"],"probeURL":"http://probe.example/204","probeInterval":"1m"}`
	burst := `,"burstObservatory":{"subjectSelector":["node-"],"pingConfig":{"destination":"http://probe.example/204","interval":"1m","sampling":3}}`
	people := []store.Rule{
		rule("lan-bypass", `{"domain":["full:direct.example"]}`, store.Target{Kind: store.TargetDirect}), // a name masir uses with a prefix
		rule("no", `{"domain":["full:no.example"],"network":"tcp"}`, store.Target{Kind: store.TargetBlock}),
		rule("pin", `{"domain":["full:pinned.example"]}`, pin("p1")),
		rule("net", `{"ip":["203.0.113.0/24"]}`, store.Target{Kind: store.TargetBlock}),
	}
	ifNon, onDemand, asIs := routed(t, "ifnon", "IPIfNonMatch", ""), routed(t, "ondemand", "IPOnDemand", ""), routed(t, "asis", "AsIs", "")
	closed := routed(t, "closed", "IPIfNonMatch", `,{"network":"tcp,udp","outboundTag":"other"}`)
	steps := provider(t, `{"remarks":"Steps",`+providerInbounds+`,
		"outbounds":[`+server("proxy", "s.example.com")+`,{"tag":"again","protocol":"loopback","settings":{"inboundTag":"second"}},{"tag":"direct","protocol":"freedom"},`+server("other", "s2.example.com")+`],
		"routing":{"rules":[
			{"inboundTag":["second"],"domain":["full:home.example"],"outboundTag":"direct"},
			{"domain":["full:home.example","full:far.example"],"outboundTag":"again"},
			{"inboundTag":["second"],"port":443,"outboundTag":"other"}]}}`)
	apps := provider(t, `{"remarks":"Protocols",`+providerInbounds+`,
		"outbounds":[`+server("proxy", "t.example.com")+`,{"tag":"block","protocol":"blackhole"}],
		"routing":{"rules":[{"protocol":["bittorrent"],"outboundTag":"block"}]}}`)
	both := []store.Rule{rule("pin", `{"domain":["full:pinned.example","full:home.example","full:far.example"]}`, pin("p1"))}
	return []stockCase{
		{name: "one server", active: &single, rules: people, pinned: map[string]subs.Config{"p1": {ID: "p1", Outbound: json.RawMessage(pinnedOut)}}},
		{name: "one server, tunnel", active: &single, tun: true, rules: people},
		{name: "one server, direct mode, a custom outbound", active: &single, direct: true, tun: true, lan: true,
			custom: `{"tag":"proxy-mine","protocol":"freedom"}`, rules: []store.Rule{rule("mine", `{"domain":["full:mine.example"]}`, store.Target{Kind: store.TargetOutbound, Tag: "proxy-mine"})}},
		{name: "nothing selected", rules: people},
		{name: "random balancer", active: balanced(`{"type":"random"}`, "", "")},
		{name: "round robin with a direct fallback", active: balanced(`{"type":"roundRobin"}`, "direct", ""), tun: true},
		{name: "fastest", active: balanced(leastPing, "direct", ping), tun: true},
		{name: "least load", active: balanced(`{"type":"leastLoad","settings":{"costs":[{"match":"node-b","value":3}]}}`, "", burst)},
		{name: "two ways to measure", active: balanced(leastPing, "", ping), rules: people, pinned: map[string]subs.Config{"p1": *balanced(`{"type":"leastLoad"}`, "", burst)}},
		{name: "names only", active: &asIs, tun: true, rules: people, pinned: map[string]subs.Config{"p1": asIs}},
		{name: "addresses if no name matches", active: &ifNon, tun: true, rules: people},
		{name: "addresses at once", active: &onDemand, rules: people},
		{name: "nothing left for the address", active: &closed},
		{name: "addresses in two scopes", active: &ifNon, rules: both, pinned: map[string]subs.Config{"p1": onDemand}},
		{name: "addresses for a pinned server alone", active: &single, rules: both, pinned: map[string]subs.Config{"p1": ifNon}},
		{name: "addresses for two alike", active: &ifNon, direct: true, rules: both, pinned: map[string]subs.Config{"p1": ifNon}},
		{name: "a provider's own steps", active: &steps, rules: people, pinned: map[string]subs.Config{"p1": steps}},
		{name: "a provider's rules for a protocol", active: &apps, tun: true},
	}
}

// What is exported has nothing of masir's in it, and the published Xray takes it.
func TestExportRunsInStockXray(t *testing.T) {
	old := goos
	t.Cleanup(func() { goos = old })
	for _, system := range []string{"darwin", "linux", "windows", "freebsd"} {
		for _, c := range stockCases(t) {
			if system != runtime.GOOS && !c.tun {
				continue // only the tunnel differs
			}
			t.Run(system+"/"+c.name, func(t *testing.T) {
				goos = system
				got := export(t, running(t, c.input(t)), stockxray.Machine{OS: system, Resolved: true})
				if i := bytes.Index(bytes.ToLower(got.JSON), []byte("masir")); i >= 0 {
					t.Errorf("masir is still in it: %s", got.JSON[max(0, i-80):min(len(got.JSON), i+80)])
				}
				var tunnels int
				var top config
				if err := json.Unmarshal(got.JSON, &top); err != nil {
					t.Fatal(err)
				}
				for _, in := range top.Inbounds {
					if in["protocol"] == "tun" {
						tunnels++
						s := in["settings"].(map[string]any)
						if s["name"] != nil || fmt.Sprint(s["dns"]) != "[198.18.0.2]" || fmt.Sprint(s["autoSystemRoutingTable"]) != "[0.0.0.0/0 ::/0]" {
							t.Errorf("tunnel = %v", s)
						}
						if takes := s["autoSystemDnsToGateway"] == true; takes != (system == "linux" || system == "freebsd") {
							t.Errorf("takes the system's DNS: %v", takes)
						}
					}
				}
				if (tunnels == 1) != c.tun || tunnels > 1 {
					t.Errorf("%d tunnels, and masir's is on: %v", tunnels, c.tun)
				}
				accepted(t, got.JSON)
			})
		}
	}
}

// The check above is worth something only if it fails for what masir runs itself.
func TestStockXrayIsTheOneThatChecks(t *testing.T) {
	program, err := stockXray()
	if err != nil {
		t.Fatal(err)
	}
	// Both are in the published module's sources alone, or in the patched ones alone.
	for name, patched := range map[string]bool{"MASIR_TUN_BLOCK_IPV6": true, "main/commands/all": false} {
		raw, err := os.ReadFile(program)
		if err != nil {
			t.Fatal(err)
		}
		if has := bytes.Contains(raw, []byte(name)); has == patched {
			t.Errorf("%q is in the program: %v", name, has)
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"outbounds":[{"protocol":"http","settings":{"servers":[{"address":"192.0.2.1","port":80}]}}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if exec.Command(program, "run", "-test", "-c", path).Run() == nil {
		t.Error("it accepts an outbound it can't build")
	}
}

// A server whose login has no user name keeps its old form in masir, which Xray refuses.
func TestExportKeepsALoginWithoutAName(t *testing.T) {
	old := subs.Config{Outbound: json.RawMessage(`{"protocol":"http","settings":{"servers":[{"address":"192.0.2.1","port":80,"users":[{"user":"","pass":""}]}]}}`)}
	got := export(t, running(t, stockCase{active: &old}.input(t)), stockxray.Machine{OS: "darwin"})
	if !strings.Contains(string(got.JSON), "Basic "+base64.StdEncoding.EncodeToString([]byte(":"))) {
		t.Errorf("the login is gone: %s", got.JSON)
	}
	accepted(t, got.JSON)
}

// plainRouter routes as Xray does with an exported config, and follows its loopbacks.
type plainRouter struct {
	*core.Instance
	first     string
	loopbacks map[string]string
}

func newPlainRouter(t *testing.T, raw []byte) plainRouter {
	t.Helper()
	cfg, err := serial.LoadJSONConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Inbound = nil
	inst, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	var top config
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	r := plainRouter{Instance: inst, first: top.Outbounds[0]["tag"].(string), loopbacks: map[string]string{}}
	for _, o := range top.Outbounds {
		if o["protocol"] == "loopback" {
			r.loopbacks[o["tag"].(string)] = o["settings"].(map[string]any)["inboundTag"].(string)
		}
	}
	return r
}

func (r plainRouter) route(t *testing.T, dest corenet.Destination, inbound, protocol string, skipDNS bool) string {
	t.Helper()
	for range 20 {
		tag := r.first
		route, err := r.Router.PickRoute(&routingsession.Context{
			Inbound:  &session.Inbound{Tag: inbound},
			Outbound: &session.Outbound{Target: dest, OriginalTarget: dest},
			Content:  &session.Content{Protocol: protocol, SkipDNSResolve: skipDNS},
		})
		if err == nil {
			tag = route.GetOutboundTag()
		}
		next, again := r.loopbacks[tag]
		if !again {
			return tag
		}
		inbound = next
		protocol = "" // a loopback forgets it
	}
	t.Fatal("the config runs in circles")
	return ""
}

// lastPart is the outbound as its provider names it, which both configs keep.
func lastPart(tag string) string { return tag[strings.LastIndex(tag, "/")+1:] }

// Every destination takes the same server, or none, before and after.
func TestExportRoutesAlike(t *testing.T) {
	old := goos
	t.Cleanup(func() { goos = old })
	goos = "darwin"
	hosts := []string{"public.example", "home.example", "blocked.example", "far.example", "late.example", "ads.example",
		"direct.example", "no.example", "pinned.example", "mine.example",
		"8.8.8.8", "192.0.2.10", "192.0.2.20", "203.0.113.5", "192.168.1.1", "1.1.1.1"}
	for _, c := range stockCases(t) {
		t.Run(c.name, func(t *testing.T) {
			// No lookup may leave the test: unknown names have no address.
			in := c.input(t)
			in.Tun = false
			in.State.Settings.DoHDNS = "https://127.0.0.1:1/dns-query"
			raw := running(t, in)
			p, err := xray.ParseProfile(raw)
			if err != nil {
				t.Fatal(err)
			}
			engine := xray.New("")
			t.Cleanup(func() { _ = engine.Close() })
			if err := engine.Apply(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			plain := newPlainRouter(t, export(t, raw, stockxray.Machine{OS: "darwin"}).JSON)
			for _, host := range hosts {
				for _, port := range []uint32{443, 8443, 53} {
					for network, dest := range map[string]corenet.Destination{
						"tcp": corenet.TCPDestination(corenet.ParseAddress(host), corenet.Port(port)),
						"udp": corenet.UDPDestination(corenet.ParseAddress(host), corenet.Port(port)),
					} {
						q := xray.RouteQuery{Port: port, Network: network, InboundTag: ProxyInboundTag}
						if dest.Address.Family().IsIP() {
							q.IP = host
						} else {
							q.Domain = host
						}
						want, err := engine.TestRoute(context.Background(), q)
						if err != nil {
							t.Fatal(err)
						}
						got := plain.route(t, dest, "proxy-in", "", false)
						a, b := lastPart(want.OutboundTag), lastPart(got)
						if strings.HasPrefix(a, "node-") && strings.HasPrefix(b, "node-") {
							continue // a balancer chose
						}
						if a != b {
							t.Errorf("%s %s:%d goes to %s, and did to %s", network, host, port, got, want.OutboundTag)
						}
					}
				}
			}
		})
	}
}

// masir's lookups never go direct, whatever a provider's rules say.
func TestExportKeepsLookupsOffDirect(t *testing.T) {
	for doh, dest := range map[string]corenet.Destination{
		"https://192.0.2.10/dns-query":   corenet.TCPDestination(corenet.ParseAddress("192.0.2.10"), 443),
		"https://home.example/dns-query": corenet.TCPDestination(corenet.ParseAddress("home.example"), 443),
	} {
		for _, c := range stockCases(t) {
			if c.active == nil || c.active.Profile == nil {
				continue
			}
			t.Run(dest.Address.String()+"/"+c.name, func(t *testing.T) {
				in := c.input(t)
				in.Tun = false
				in.State.Settings.DoHDNS = doh
				plain := newPlainRouter(t, export(t, running(t, in), stockxray.Machine{OS: "darwin"}).JSON)
				got := lastPart(plain.route(t, dest, "dns", "https", true))
				if !slices.Contains([]string{"proxy", "other", "node-a", "node-b"}, got) {
					t.Errorf("a lookup goes to %q", got)
				}
			})
		}
	}
}

// exit is a server or a way out that answers every connection with its own name.
func exit(t *testing.T, name string, proxy bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				r := bufio.NewReader(conn)
				if proxy {
					if _, err := http.ReadRequest(r); err != nil {
						return
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
				}
				if _, err := http.ReadRequest(r); err != nil {
					return
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(name), name)
			}()
		}
	}()
	return l.Addr().String()
}

// The published Xray, running, sends real connections where masir does. This is what
// shows that a loopback keeps what the provider's rules look at.
func TestStockXrayConnectsAlike(t *testing.T) {
	out := func(tag, protocol, address string) string {
		if protocol == "freedom" {
			return fmt.Sprintf(`{"tag":%q,"protocol":"freedom","settings":{"redirect":%q}}`, tag, address)
		}
		host, port, _ := net.SplitHostPort(address)
		return fmt.Sprintf(`{"tag":%q,"protocol":%q,"settings":{"address":%q,"port":%s}}`, tag, protocol, host, port)
	}
	c := provider(t, `{"remarks":"Live",`+providerInbounds+`,
		"dns":{"hosts":{"near.example":"192.0.2.10"}},
		"outbounds":[`+out("proxy", "http", exit(t, "proxy", true))+`,`+out("direct", "freedom", exit(t, "direct", false))+`,`+out("web", "http", exit(t, "web", true))+`,
			{"tag":"again","protocol":"loopback","settings":{"inboundTag":"second"}},`+out("step", "http", exit(t, "step", true))+`],
		"routing":{"domainStrategy":"IPIfNonMatch","rules":[
			{"inboundTag":["second"],"protocol":["http"],"outboundTag":"step"},
			{"domain":["full:steps.example"],"outboundTag":"again"},
			{"domain":["full:name.example"],"outboundTag":"direct"},
			{"ip":["192.0.2.0/24"],"outboundTag":"direct"},
			{"protocol":["http"],"port":8080,"outboundTag":"web"}]}}`)
	in := stockCase{active: &c, rules: []store.Rule{rule("no", `{"domain":["full:no.example"]}`, store.Target{Kind: store.TargetBlock})}}.input(t)
	in.LogDir = ""
	in.State.Settings.DoHDNS = "https://127.0.0.1:1/dns-query"
	var top map[string]any
	if err := json.Unmarshal(running(t, in), &top); err != nil {
		t.Fatal(err)
	}
	// The test is in one process with masir's Xray, whose own connections go direct.
	routing := top["routing"].(map[string]any)
	routing["rules"] = slices.DeleteFunc(routing["rules"].([]any), func(r any) bool { return r.(map[string]any)["process"] != nil })
	raw, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}

	ask := func(t *testing.T) map[string]string {
		t.Helper()
		proxy := &url.URL{Scheme: "socks5h", Host: fmt.Sprintf("127.0.0.1:%d", in.State.Settings.ProxyPort)}
		client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
		got := map[string]string{}
		var mu sync.Mutex
		var wait sync.WaitGroup
		// The last three are connections to an address, whose name Xray reads from them.
		for at, host := range map[string]string{
			"http://steps.example": "", "http://name.example": "", "http://near.example": "", "http://no.example": "",
			"http://192.0.2.1:8080": "", "http://198.51.100.1:8080": "", "http://198.51.100.1": "", "http://198.51.100.2": "name.example", "http://198.51.100.3": "steps.example", "http://198.51.100.4": "no.example",
		} {
			wait.Go(func() {
				answer := "refused"
				req, err := http.NewRequest(http.MethodGet, at, nil)
				if err != nil {
					t.Error(err)
					return
				}
				req.Host = host
				if res, err := client.Do(req); err == nil {
					body, _ := io.ReadAll(res.Body)
					_ = res.Body.Close()
					answer = string(body)
				}
				mu.Lock()
				defer mu.Unlock()
				got[at+" "+host] = answer
			})
		}
		wait.Wait()
		return got
	}

	answers := map[string]string{
		"http://steps.example ": "step", "http://name.example ": "direct", "http://near.example ": "direct", "http://no.example ": "refused",
		"http://192.0.2.1:8080 ": "direct", "http://198.51.100.1:8080 ": "web", "http://198.51.100.1 ": "proxy",
		"http://198.51.100.2 name.example": "direct", "http://198.51.100.3 steps.example": "step", "http://198.51.100.4 no.example": "refused",
	}
	check := func(who string) {
		t.Helper()
		got := ask(t)
		for at, name := range answers {
			if got[at] != name {
				t.Errorf("%s: %s answers from %q, want %q", who, at, got[at], name)
			}
		}
	}

	// Connections meet a provider's rules in masir only with the patched Xray, as `make test`
	// and scripts/with-xray.sh have it.
	if os.Getenv("MASIR_XRAY_SOURCE") != "" {
		p, err := xray.ParseProfile(raw)
		if err != nil {
			t.Fatal(err)
		}
		engine := xray.New("")
		if err := engine.Apply(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		check("masir")
		if err := engine.Close(); err != nil {
			t.Fatal(err)
		}
	}

	program, err := stockXray()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, export(t, raw, stockxray.Machine{OS: runtime.GOOS}).JSON, 0o600); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	cmd := exec.Command(program, "run", "-c", path)
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	address := fmt.Sprintf("127.0.0.1:%d", in.State.Settings.ProxyPort)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("it doesn't start: %v\n%s", err, said.String())
		}
	}
	check("Xray")
}
