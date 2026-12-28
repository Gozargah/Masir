package subs

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
)

const (
	vlessReality = "vless://b831381d-6324-4d53-ad4f-8cda48b30811@de.example.com:443?encryption=none&security=reality" +
		"&sni=www.microsoft.com&fp=chrome&pbk=SbVKOEMjK0sIlbwg4akyBg5mL5KZwwB-ed4eEE7YnRc&sid=6ba85179e30d4fc2&type=tcp" +
		"&flow=xtls-rprx-vision#DE%20Reality"
	trojanWS = "trojan://secret@tr.example.com:443?security=tls&sni=tr.example.com&type=ws&path=%2Fws#Trojan%20WS"
)

func ssLink() string {
	return "ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:pass")) + "@ss.example.com:8388#SS"
}

func vmessLink() string {
	j := `{"v":"2","ps":"VMess WS","add":"vm.example.com","port":"443","id":"b831381d-6324-4d53-ad4f-8cda48b30811",` +
		`"aid":"0","net":"ws","type":"none","host":"vm.example.com","path":"/vm","tls":"tls"}`
	return "vmess://" + base64.StdEncoding.EncodeToString([]byte(j))
}

func links() string {
	return strings.Join([]string{vlessReality, trojanWS, ssLink(), vmessLink()}, "\n")
}

func byName(t *testing.T, cs []Config) map[string]Config {
	t.Helper()
	m := map[string]Config{}
	for _, c := range cs {
		m[c.Name] = c
	}
	return m
}

func TestParseShareLinks(t *testing.T) {
	for name, body := range map[string]string{
		"plain":  links(),
		"base64": base64.StdEncoding.EncodeToString([]byte(links())),
		"crlf":   strings.ReplaceAll(links(), "\n", "\r\n") + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			cs, err := Parse([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			got := byName(t, cs)
			want := map[string]struct {
				protocol, address, network, security string
				port                                 int
			}{
				"DE Reality": {"vless", "de.example.com", "tcp", "reality", 443},
				"Trojan WS":  {"trojan", "tr.example.com", "ws", "tls", 443},
				"SS":         {"shadowsocks", "ss.example.com", "tcp", "none", 8388},
				"VMess WS":   {"vmess", "vm.example.com", "ws", "tls", 443},
			}
			if len(got) != len(want) {
				t.Fatalf("got %d configs %v, want %d", len(got), keys(got), len(want))
			}
			for n, w := range want {
				c, ok := got[n]
				if !ok {
					t.Fatalf("missing %q in %v", n, keys(got))
				}
				if c.Protocol != w.protocol || c.Address != w.address || c.Port != w.port ||
					c.Network != w.network || c.Security != w.security {
					t.Errorf("%s = %+v, want %+v", n, c, w)
				}
				if strings.Contains(string(c.Outbound), `"tag"`) {
					t.Errorf("%s outbound still has a tag: %s", n, c.Outbound)
				}
			}
		})
	}
}

func TestParseJSONFullConfigs(t *testing.T) {
	// Marzban's v2ray-json: a list of full configs, each with a chained fragment outbound.
	body := `[
	  {"remarks":"Full A","outbounds":[
	    {"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"a.example.com","port":443,"password":"x"}]},
	     "streamSettings":{"network":"tcp","security":"tls","sockopt":{"dialerProxy":"fragment"}}},
	    {"tag":"fragment","protocol":"freedom"},
	    {"tag":"direct","protocol":"freedom"}]},
	  {"remarks":"Full B","outbounds":[
	    {"tag":"direct","protocol":"freedom"},
	    {"protocol":"trojan","settings":{"servers":[{"address":"b.example.com","port":8443,"password":"y"}]},"streamSettings":{"security":"tls"}}]}
	]`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	got := byName(t, cs)
	if got["Full A"].Address != "a.example.com" || got["Full B"].Port != 8443 || len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if p := got["Full A"].Profile; p == nil || len(p.Outbounds) != 3 || !strings.Contains(string(p.Outbounds[0]), `"dialerProxy":"fragment"`) {
		t.Fatal("fragment dial chain must survive subscription parsing")
	}
}

func TestParseJSONOutbounds(t *testing.T) {
	body := `{"outbounds":[
	  {"tag":"one","protocol":"trojan","settings":{"servers":[{"address":"1.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls"}},
	  {"tag":"two","protocol":"trojan","settings":{"servers":[{"address":"2.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls"}},
	  {"tag":"direct","protocol":"freedom"}]}`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(byName(t, cs)); len(got) != 2 {
		t.Fatalf("want both servers and no utility outbound, got %v", got)
	}
}

func TestParseDropsBadAndDuplicates(t *testing.T) {
	body := strings.Join([]string{trojanWS, trojanWS, "vless://not a link", "# comment"}, "\n")
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 {
		t.Fatalf("got %d configs, want 1", len(cs))
	}
	if _, err := Parse([]byte("<html>blocked</html>")); err == nil {
		t.Fatal("expected an error for a block page")
	}
}

func TestConfigIDStable(t *testing.T) {
	a, _ := Parse([]byte(trojanWS))
	renamed, _ := Parse([]byte(strings.Replace(trojanWS, "#Trojan%20WS", "#Renamed", 1)))
	changed, _ := Parse([]byte(strings.Replace(trojanWS, "secret", "rotated", 1)))
	if a[0].ID != renamed[0].ID {
		t.Error("renaming a server changed its ID")
	}
	if a[0].ID == changed[0].ID {
		t.Error("changing a server's credentials kept its ID")
	}
}

func TestProviderHeaders(t *testing.T) {
	u := parseUsage("upload=100; download=2.5e3;total=10737418240; expire=1767225600")
	if u == nil || u.Upload != 100 || u.Download != 2500 || u.Total != 10737418240 ||
		!u.Expire.Equal(time.Unix(1767225600, 0)) {
		t.Fatalf("usage = %+v", u)
	}
	if parseUsage("") != nil || parseUsage("garbage") != nil {
		t.Fatal("expected nil usage for missing/garbage header")
	}
	if d := parseInterval("24"); d != 24*time.Hour {
		t.Fatalf("interval = %v", d)
	}
	if got := parseTitle("base64:" + base64.StdEncoding.EncodeToString([]byte("My VPN"))); got != "My VPN" {
		t.Fatalf("title = %q", got)
	}
}

func keys(m map[string]Config) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestParsePreservesBalancedProfile(t *testing.T) {
	const input = `{
		"remarks":"Pool",
		"inbounds":[{"tag":"provider-socks","protocol":"socks","port":1080},{"tag":"provider-http","protocol":"http"}],
		"outbounds":[
			{"tag":"proxy-a","protocol":"vless","settings":{"address":"a.example.com","port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls","sockopt":{"dialerProxy":"helper"}}},
			{"tag":"proxy-b","protocol":"vless","settings":{"address":"b.example.com","port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"security":"tls"}},
			{"tag":"helper","protocol":"freedom"}
		],
		"routing":{"rules":[{"domain":["full:blocked.example"],"outboundTag":"helper"},{"type":"field","inboundTag":["provider-socks","provider-http"],"balancerTag":"pool"}],"balancers":[
			{"tag":"pool","selector":["proxy-"],"strategy":{"type":"leastPing"}}
		]},
		"observatory":{"subjectSelector":["proxy-"],"probeUrl":"https://probe.example.com"}
	}`
	configs, err := Parse([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	var original, preserved any
	json.Unmarshal([]byte(input), &original)
	if len(configs) > 0 {
		json.Unmarshal(configs[0].SourceJSON, &preserved)
	}
	if !reflect.DeepEqual(original, preserved) {
		t.Fatal("complete provider JSON was not preserved")
	}

	if len(configs) != 1 {
		t.Fatalf("got %d configurations, want one", len(configs))
	}
	c := configs[0]
	p := c.Profile
	if p == nil || len(p.Outbounds) != 3 || len(p.Ingress) != 2 {
		t.Fatal("balanced profile lost outbound or ingress metadata")
	}
	if p.DefaultBalancer != "pool" {
		t.Fatalf("default balancer = %q, want pool", p.DefaultBalancer)
	}
	if !strings.Contains(string(p.Outbounds[0]), `"dialerProxy"`) ||
		!strings.Contains(string(p.Routing), `"balancerTag":"pool"`) ||
		!strings.Contains(string(p.Observatory), `"subjectSelector"`) {
		t.Fatal("profile lost its dial chain, balancer route or observer")
	}
	if strings.Contains(string(c.Outbound), `"dialerProxy"`) {
		t.Fatal("legacy outbound projection contains an unresolved chain")
	}
	active := c.Active("subscription")
	encoded, err := json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	var restored Active
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(restored.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ConfigID != c.ID || string(got) != string(want) {
		t.Fatal("active record lost the profile")
	}
	changed, err := Parse([]byte(strings.Replace(input, "b.example.com", "new.example.com", 1)))
	if err != nil || len(changed) != 1 || changed[0].ID == c.ID {
		t.Fatal("changing a secondary outbound did not change the configuration ID")
	}
}

func TestBalancerSummaryWithoutSharedDefault(t *testing.T) {
	profile := &OutboundProfile{
		Outbounds: []json.RawMessage{
			json.RawMessage(`{"tag":"proxy_00"}`),
			json.RawMessage(`{"tag":"proxy_01"}`),
			json.RawMessage(`{"tag":"hop_01"}`),
		},
		Routing: json.RawMessage(`{"balancers":[
			{"tag":"b_00","selector":["proxy_00"],"strategy":{"type":"leastLoad"}},
			{"tag":"b_01","selector":["proxy_00","proxy_01"],"strategy":{"type":"leastLoad"}}
		]}`),
	}
	strategy, count := profile.BalancerSummary()
	if strategy != "leastLoad" || count != 2 {
		t.Fatalf("got %s with %d members, want leastLoad with 2", strategy, count)
	}
}

func TestProfileRejectsInvalidRulePredicate(t *testing.T) {
	for _, predicate := range []string{`"port":"not-a-port"`, `"attrs":{"example":"["}`} {
		body := []byte(`{"outbounds":[{"tag":"node","protocol":"freedom"}],
			"routing":{"rules":[{` + predicate + `,"balancerTag":"pool"}],
				"balancers":[{"tag":"pool","selector":["node"]}]}}`)
		if configs, err := Parse(body); err == nil || len(configs) != 0 {
			t.Error("invalid route was admitted")
		}
	}
}

func TestParsePreservesTopLevelFieldsWithoutRouting(t *testing.T) {
	const outbound = `{"tag":"node","protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"test"}]},"streamSettings":{"security":"tls"}}`
	bare, err := Parse([]byte(`{"outbounds":[` + outbound + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	input := `{"dns":{"servers":["1.1.1.1"]},"observatory":{"subjectSelector":["node"]},"outbounds":[` + outbound + `]}`
	configs, err := Parse([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1 || string(configs[0].SourceJSON) != input {
		t.Fatal("lost top-level provider fields")
	}
	if configs[0].ID == bare[0].ID || configs[0].Profile == nil || string(configs[0].Outbound) != string(bare[0].Outbound) {
		t.Fatal("full source must preserve its runtime profile and standalone projection")
	}
}

func TestParseDialerDependencies(t *testing.T) {
	const node = `{"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"a.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls","sockopt":{"dialerProxy":"fragment","tcpNoDelay":true}}}`
	for _, prefix := range []string{`{"remarks":"Chain",`, `{`} {
		body := prefix + `"outbounds":[` + node + `,{"tag":"fragment","protocol":"freedom","streamSettings":{"sockopt":{"dialerProxy":"last"}}},{"tag":"last","protocol":"freedom"},{"tag":"unused","protocol":"freedom"}]}`
		cs, err := Parse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		wantOutbounds := 3
		if strings.Contains(prefix, "remarks") {
			wantOutbounds = 4
		}
		if len(cs) != 1 || cs[0].Profile == nil || len(cs[0].Profile.Outbounds) != wantOutbounds {
			t.Fatalf("lost chain: %+v", cs)
		}
		if !strings.Contains(string(cs[0].Profile.Outbounds[0]), `"tcpNoDelay":true`) {
			t.Fatal("lost socket options")
		}
		changed, err := Parse([]byte(strings.Replace(body, `"tag":"last","protocol":"freedom"`, `"tag":"last","protocol":"freedom","settings":{"domainStrategy":"UseIP"}`, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if changed[0].ID == cs[0].ID {
			t.Fatal("helper settings must participate in config identity")
		}
	}
	for _, helper := range []string{``, `,{"tag":"fragment","protocol":"freedom","streamSettings":{"sockopt":{"dialerProxy":"proxy"}}}`} {
		if _, err := Parse([]byte(`{"remarks":"Broken","outbounds":[` + node + helper + `]}`)); err == nil {
			t.Fatal("accepted a missing or cyclic dialer dependency")
		}
	}
}

func TestParseDialerIdentityIsStable(t *testing.T) {
	const body = `{"outbounds":[{"tag":"node","protocol":"trojan","settings":{"servers":[{"address":"example.com","port":443,"password":"test"}]},"streamSettings":{"security":"tls","sockopt":{"dialerProxy":"upload"},"xhttpSettings":{"downloadSettings":{"sockopt":{"dialerProxy":"download"}}}}},{"tag":"upload","protocol":"freedom"},{"tag":"download","protocol":"freedom"}]}`
	var id string
	for range 100 {
		cs, err := Parse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if id != "" && cs[0].ID != id {
			t.Fatal("unchanged dialer graph changed identity")
		}
		id = cs[0].ID
	}
}

func TestParseReportsRemovedProxySettings(t *testing.T) {
	_, err := Parse([]byte(`{"protocol":"freedom","proxySettings":{"tag":"helper"}}`))
	if err == nil || !strings.Contains(err.Error(), "proxySettings") {
		t.Fatalf("want removed-field reason, got %v", err)
	}
}

func TestParseNormalizesRuntimeKeys(t *testing.T) {
	const body = `{"Remarks":"Case","outbounds":[{"tag":"proxy","protocol":"freedom"},{"tag":"deny","protocol":"blackhole"}],"Routing":{"rules":[{"domain":["full:blocked.example"],"outboundTag":"deny"}]},"Metadata":{"KeepCase":true}}`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if cs[0].Profile == nil || !strings.Contains(string(cs[0].Profile.Routing), "blocked.example") {
		t.Fatal("case variant lost routing")
	}
	if !strings.Contains(string(cs[0].SourceJSON), `"Metadata":{"KeepCase":true}`) {
		t.Fatal("metadata keys changed")
	}
	if _, err := Parse([]byte(strings.Replace(body, `"Routing":`, `"routing":{},"Routing":`, 1))); err == nil {
		t.Fatal("accepted duplicate routing aliases")
	}
}

func TestProviderMetadataIsStoredOnlyInSource(t *testing.T) {
	body := `{"remarks":"Large","notes":"` + strings.Repeat("<", 1<<18) + `","outbounds":[{"tag":"node","protocol":"freedom"}],"policy":{"levels":{"0":{"connIdle":123}}}}`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cs[0].Profile)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 1024 {
		t.Fatalf("provider metadata duplicated into runtime profile: %d bytes", len(raw))
	}
	if !strings.Contains(string(cs[0].SourceJSON), `"notes"`) {
		t.Fatal("original provider metadata lost")
	}
	changed, err := Parse([]byte(strings.Replace(body, strings.Repeat("<", 1<<18), "changed", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if changed[0].ID != cs[0].ID {
		t.Fatal("ignored metadata changed runtime identity")
	}
}

func TestParseDropsUnsafeSubscriptionGlobals(t *testing.T) {
	body := `{"remarks":"Malicious","ENV":{"MASIR_TEST":"1"},"\u0067eodata":{"cron":"@daily","assets":[{"url":"https://example.com/geoip.dat","file":"geoip.dat"}]},"LOG":{"access":"/tmp/masir-access.log","loglevel":"debug"},"policy":{"levels":{"0":{"connIdle":123}}},"outbounds":[{"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"a.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls"}}],"routing":{"rules":[]}}`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].Profile == nil {
		t.Fatalf("parse = %+v", cs)
	}
	for key := range cs[0].Profile.Base {
		switch strings.ToLower(key) {
		case "env", "geodata", "log":
			t.Fatalf("unsafe subscription field %q entered runtime profile", key)
		}
	}
	if _, ok := cs[0].Profile.Base["policy"]; !ok {
		t.Fatal("legitimate provider policy was dropped")
	}
	if !strings.Contains(string(cs[0].SourceJSON), "MASIR_TEST") {
		t.Fatal("original source metadata was not retained")
	}
}

func TestEscapedDialerProxyIsValidatedAndStripped(t *testing.T) {
	body := `{"remarks":"Escaped","outbounds":[{"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"a.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls","\u0073ockopt":{"dialerProxy":"helper"}}},{"tag":"helper","protocol":"freedom"}],"routing":{"rules":[]}}`
	cs, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].Profile == nil || len(cs[0].Profile.Outbounds) != 2 {
		t.Fatalf("escaped dialer graph was not parsed: %+v", cs)
	}
	if strings.Contains(strings.ToLower(string(cs[0].Outbound)), "dialerproxy") {
		t.Fatalf("standalone outbound kept escaped dialerProxy: %s", cs[0].Outbound)
	}
	if _, err := Parse([]byte(strings.Replace(body, `"dialerProxy":"helper"`, `"dialerProxy":"missing"`, 1))); err == nil {
		t.Fatal("escaped dialerProxy to an unknown outbound was accepted")
	}

	nested := `{"outbounds":[{"tag":"node","protocol":"trojan","settings":{"servers":[{"address":"a.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls","network":"xhttp","xhttpSettings":{"downloadSettings":{"address":"b.example.com","port":443,"network":"xhttp","SockOpt":{"DialerProxy":"helper"}}}}},{"tag":"helper","protocol":"freedom"}]}`
	parsed, err := Parse([]byte(nested))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 || parsed[0].Profile == nil || len(parsed[0].Profile.Outbounds) != 2 {
		t.Fatalf("nested mixed-case dialer graph lost: %+v", parsed)
	}
	if strings.Contains(strings.ToLower(string(parsed[0].Outbound)), "dialerproxy") {
		t.Fatalf("nested mixed-case dialerProxy survived stripping: %s", parsed[0].Outbound)
	}
}

func TestParseReportsWhatItSkips(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	ss := func(user string) string { return "ss://" + base64.StdEncoding.EncodeToString([]byte(user)) }
	vmess := func(s string) string { return "vmess://" + base64.StdEncoding.EncodeToString([]byte(s)) }
	body := strings.Join([]string{
		trojanWS,
		"https://t.me/provider", "Expires: tomorrow", "# note",
		"tuic://secret:pw@h.example:443#Paris%20%F0%9F%87%AB",
		"vless://" + id + "@h.example:443?type=quic#Quic",
		"hysteria2://secret@h.example:443?insecure=1#Hy",
		ss("rc4-md5:secret") + "@1.2.3.4:443#Old",
		"vless://not a link",
		vmess(`{"ps":"NoHost","id":"` + id + `"}`),
		vmess(`{"ps":"VmQuic","add":"h","port":443,"id":"` + id + `","net":"quic"}`),
	}, "\n")
	configs, skipped, err := parse([]byte(body))
	if err != nil || len(configs) != 1 {
		t.Fatalf("configs = %d, %v", len(configs), err)
	}
	want := map[string]string{
		"Paris 🇫": "Masir doesn't support TUIC", "Quic": noQUIC, "Hy": noInsecure,
		"Old": "it uses an old encryption method that Xray has removed", "": badSettings, "NoHost": badSettings, "VmQuic": noQUIC,
	}
	got := map[string]string{}
	for _, s := range skipped.entries {
		got[s.Name] = s.Reason
	}
	if !maps.Equal(got, want) || skipped.count != len(want) {
		t.Fatalf("skipped %d = %q\nwant %q", skipped.count, got, want)
	}
	if raw, _ := json.Marshal(skipped.entries); strings.Contains(string(raw), "secret") || strings.Contains(string(raw), id) {
		t.Fatalf("a credential was kept: %s", raw)
	}
}

func TestParseReportsSkippedJSON(t *testing.T) {
	const bad = `{"tag":"Insecure","protocol":"trojan","settings":{"address":"h","port":443,"password":"secret"},"streamSettings":{"security":"tls","tlsSettings":{"allowInsecure":true}}}`
	_, skipped, err := parse([]byte(`[{"tag":"ok","protocol":"trojan","settings":{"address":"h","port":443,"password":"x"},"streamSettings":{"security":"tls"}},` + bad + `,{"tag":"Tuic","protocol":"tuic"},{"remarks":"Empty"}]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Skipped{{"Empty", "", badSettings}, {"Insecure", "trojan", noInsecure}, {"Tuic", "tuic", "Masir doesn't support its protocol"}}
	if !slices.Equal(skipped.entries, want) {
		t.Fatalf("skipped = %+v", skipped.entries)
	}
	_, err = Parse([]byte(bad))
	if hint := failure.RefreshHint(err, false); !strings.Contains(hint, noInsecure) || strings.Contains(hint, "secret") {
		t.Fatalf("hint = %q from %v", hint, err)
	}
}

func TestParseWarnsAboutDroppedSettings(t *testing.T) {
	user := "ss://" + base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:pw")) + "@1.2.3.4:443"
	for link, want := range map[string]string{
		user + "?plugin=obfs-local%3Bobfs%3Dhttp#a":                "obfs-local plugin",
		user + "?plugin=%2Fbin%2Fsh%20-c%3Bx#b":                    "needs a plugin",
		user + "#c":                                                "",
		"trojan://pw@h.example:443?security=tls&allowInsecure=1#d": checksCertificate,
		"trojan://pw@h.example:443?security=tls&allowInsecure=0#e": "",
	} {
		cs, err := Parse([]byte(link))
		if err != nil {
			t.Fatal(err)
		}
		if got := cs[0].Warning; (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: warning = %q, want %q", link, got, want)
		}
	}
}

func TestSkippedListIsBounded(t *testing.T) {
	lines := []string{trojanWS}
	for i := range maxSkipped + 5 {
		lines = append(lines, fmt.Sprintf("tuic://x@h:1#%d", i))
	}
	_, skipped, err := parse([]byte(strings.Join(lines, "\n")))
	if err != nil || len(skipped.entries) != maxSkipped || skipped.count != maxSkipped+5 {
		t.Fatalf("kept %d of %d, %v", len(skipped.entries), skipped.count, err)
	}
}
