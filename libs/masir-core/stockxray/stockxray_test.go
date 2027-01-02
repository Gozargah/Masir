package stockxray

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The published Xray reads exported configs in libs/masir-daemon/internal/compose, where
// masir's own are composed.

func exported(t *testing.T, raw string, m Machine) (obj, []string) {
	t.Helper()
	c, err := Export([]byte(raw), m)
	if err != nil {
		t.Fatal(err)
	}
	var top obj
	if err := json.Unmarshal(c.JSON, &top); err != nil {
		t.Fatal(err)
	}
	return top, c.Notes
}

func rulesFor(top obj, inbound string) []string {
	var out []string
	for _, r := range objects(top["routing"].(obj)["rules"]) {
		if slices.Contains(list(r["inboundTag"]), inbound) {
			out = append(out, fmt.Sprintf("%v%v>%v%v", r["domain"], r["ip"], text(r["outboundTag"]), text(r["balancerTag"])))
		}
	}
	return out
}

func scoped(scope, outbounds string) string {
	return `{"inbounds":[{"tag":"masir-proxy"}],"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}` + outbounds + `],
		"routing":{"balancers":[{"tag":"masir-fallback","selector":["direct"]}],"rules":[{"ruleTag":"masir-default-route","network":"tcp,udp","outboundTag":"masir-profile-route/masir-profile/active-1/"}]},
		"masirProfileRoutes":{"masir-profile-route/masir-profile/active-1/":` + scope + `}}`
}

func TestExportRefusesWhatItDoesNotKnow(t *testing.T) {
	if _, err := Export([]byte(`{"masirTomorrow":{}}`), Machine{}); err == nil || !strings.Contains(err.Error(), "masirTomorrow") {
		t.Errorf("err = %v", err)
	}
	if _, err := Export([]byte(`{`), Machine{}); err == nil {
		t.Error("took broken JSON")
	}
}

// A provider with one answer needs no loopback.
func TestExportKeepsOneAnswerShort(t *testing.T) {
	p := "masir-profile/active-1/"
	top, _ := exported(t, scoped(`{"rules":[{"network":"tcp,udp","balancerTag":"`+p+`pool"}],"balancers":[{"tag":"`+p+`pool","selector":["`+p+`n"],"fallbackTag":"`+p+`n1"}],"firstOutbound":"`+p+`n1"}`,
		`,{"tag":"`+p+`n1","protocol":"vless"}`), Machine{})
	rules := objects(top["routing"].(obj)["rules"])
	if len(rules) != 1 || rules[0]["balancerTag"] != "selected/pool" || len(objects(top["outbounds"])) != 3 {
		t.Errorf("config = %v", top)
	}
	if b := objects(top["routing"].(obj)["balancers"]); len(b) != 1 || b[0]["fallbackTag"] != nil {
		t.Errorf("a fallback needs an observatory in Xray: %v", b)
	}
}

// masir ends a connection that goes in a circle; plain Xray would never.
func TestExportEndsCircles(t *testing.T) {
	p := "masir-profile/active-1/"
	loop := func(tag string) string { return `,{"tag":"` + p + tag + `","protocol":"blackhole"}` }
	top, _ := exported(t, scoped(`{"rules":[
			{"domain":["a.example"],"outboundTag":"`+p+`one"},
			{"inboundTag":["`+p+`step/s1"],"domain":["b.example"],"outboundTag":"`+p+`two"}],
		"firstOutbound":"`+p+`n1","loopbacks":{"`+p+`one":"s1","`+p+`two":"s2"}}`,
		loop("one")+loop("two")+`,{"tag":"`+p+`n1","protocol":"vless"}`), Machine{})
	for inbound, want := range map[string]string{
		"routes/selected":       "[[a.example]<nil>>routes/selected/s1 <nil><nil>>selected/n1]",
		"routes/selected/s1":    "[[a.example]<nil>>block [b.example]<nil>>routes/selected/s1/s2 <nil><nil>>selected/n1]",
		"routes/selected/s1/s2": "[[a.example]<nil>>block <nil><nil>>selected/n1]",
	} {
		if got := fmt.Sprint(rulesFor(top, inbound)); got != want {
			t.Errorf("%s: %s, want %s", inbound, got, want)
		}
	}
	for _, o := range objects(top["outbounds"]) {
		if o["tag"] == "selected/one" || o["tag"] == "selected/two" {
			t.Errorf("a placeholder is left: %v", o)
		}
	}
}

// Xray runs one observatory. The burst one can stand in for the other.
func TestExportMergesObservers(t *testing.T) {
	top, notes := exported(t, `{"inbounds":[{"tag":"a"}],"masirObservers":[
		{"observatory":{"subjectSelector":["a/"],"probeURL":"http://a.example"}},
		{"burstObservatory":{"subjectSelector":["b/"],"pingConfig":{"interval":"1m"}}}]}`, Machine{})
	burst, _ := top["burstObservatory"].(obj)
	if top["observatory"] != nil || fmt.Sprint(burst["subjectSelector"]) != "[a/ b/]" || burst["pingConfig"] == nil {
		t.Errorf("config = %v", top)
	}
	if !strings.Contains(fmt.Sprint(notes), "measure") {
		t.Errorf("notes = %q", notes)
	}
}

func TestExportSaysWhatTheTunnelLacks(t *testing.T) {
	tun := `{"inbounds":[{"tag":"tun-in","protocol":"tun","settings":{"name":"utun9","dns":["127.0.2.2"],"gateway":["198.18.0.1/30"]}}]}`
	for name, c := range map[string]struct {
		machine         Machine
		raw             string
		says, doesntSay []string
	}{
		"off":      {Machine{OS: "linux"}, `{"inbounds":[]}`, []string{"masir is off"}, []string{"SSH", "ports"}},
		"proxy":    {Machine{OS: "linux"}, `{"inbounds":[{"tag":"masir-proxy"}]}`, []string{"same ports"}, []string{"SSH", "DNS", "root"}},
		"macOS":    {Machine{OS: "darwin"}, tun, []string{"needs root", "DNS"}, []string{"SSH"}},
		"resolved": {Machine{OS: "linux", Resolved: true}, tun, []string{"SSH"}, []string{"1.1.1.1"}},
		"Alpine":   {Machine{OS: "linux"}, tun, []string{"SSH", "1.1.1.1"}, nil},
		"Windows":  {Machine{OS: "windows"}, tun, []string{"wintun.dll"}, []string{"SSH", "1.1.1.1"}},
		"rules":    {Machine{OS: "windows"}, `{"inbounds":[{}],"routing":{"rules":[{"domain":["geosite:x"]}]}}`, []string{"geosite.dat"}, nil},
	} {
		top, notes := exported(t, c.raw, c.machine)
		said := strings.Join(notes, "\n")
		for _, want := range c.says {
			if !strings.Contains(said, want) {
				t.Errorf("%s: doesn't say %q: %s", name, want, said)
			}
		}
		for _, no := range c.doesntSay {
			if strings.Contains(said, no) {
				t.Errorf("%s: says %q: %s", name, no, said)
			}
		}
		if name == "Alpine" { // no IPv6 address, so no IPv6 route either
			s := objects(top["inbounds"])[0]["settings"].(obj)
			if fmt.Sprint(s["autoSystemRoutingTable"]) != "[0.0.0.0/0]" || s["autoSystemDnsToGateway"] != nil {
				t.Errorf("tunnel = %v", s)
			}
		}
	}
}

func TestExportKeepsNamesApart(t *testing.T) {
	top, _ := exported(t, `{"dns":{"tag":"masir-dns"},"inbounds":[{"tag":"dns"}],"routing":{"rules":[
		{"ruleTag":"lan-bypass","outboundTag":"direct"},{"ruleTag":"masir-lan-bypass","outboundTag":"direct"}]}}`, Machine{})
	rules := objects(top["routing"].(obj)["rules"])
	if top["dns"].(obj)["tag"] != "dns-2" || rules[0]["ruleTag"] != "lan-bypass" || rules[1]["ruleTag"] != "lan-bypass-2" {
		t.Errorf("config = %v", top)
	}
}

func TestHasPort(t *testing.T) {
	for _, c := range []struct {
		ports any
		want  bool
	}{{json.Number("443"), true}, {"443", true}, {"1-1024,8443", true}, {"80, 443", true}, {"80", false}, {"", false}, {json.Number("53"), false}} {
		if got := hasPort(c.ports, 443); got != c.want {
			t.Errorf("hasPort(%v) = %v", c.ports, got)
		}
	}
}
