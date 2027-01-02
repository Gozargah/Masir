package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The rules people make most, each from the empty page to the daemon.
func TestCommonRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		do            func(rulePages)
		match, target string
	}{
		{"an app through the proxy", func(r rulePages) {
			r.click("An app", "Pick Spotify")
			r.shows("THIS APP", "Spotify")
			r.click("Proxy")
			r.shows("Spotify goes through the proxy. Checked first, before your 3 other rules.")
		}, `{"process":["/Applications/Spotify.app/"]}`, "proxy"},
		{"a program by its path", func(r rulePages) {
			r.click("An app")
			r.write("/usr/local/bin/syncthing")
			r.click("Add syncthing", "Direct")
		}, `{"process":["/usr/local/bin/syncthing"]}`, "direct"},
		{"a bank from its link, with Enter", func(r rulePages) {
			r.click("A website or service")
			r.write("https://www.mybank.com/login?next=/")
			r.tt.KeyPress(0, ui.KeyEnter)
			r.settle()
			r.on(ruleEditPath)
			r.click("Direct")
		}, `{"domain":["domain:mybank.com"]}`, "direct"},
		{"a country's websites", func(r rulePages) {
			r.click("A country", "Iran", "Websites only. Names on the Iran Websites list", "Use Iran", "Direct")
		}, `{"domain":["geosite:category-ir"]}`, "direct"},
		{"a country's addresses", func(r rulePages) {
			r.click("A country")
			r.write("ira")
			r.click("Iran", "Addresses only. Servers located in Iran", "Use Iran")
			r.shows("THIS ADDRESS", "Iran", "Servers located there")
			r.click("Direct")
		}, `{"ip":["geoip:ir"]}`, "direct"},
		{"a country without a list of websites", func(r rulePages) {
			r.click("A country", "Germany")
			r.shows("There is no list of its websites.")
			r.click("Use Germany", "Direct")
		}, `{"ip":["geoip:de"]}`, "direct"},
		{"ads blocked", func(r rulePages) {
			r.click("A website or service", "Pick Ads & Trackers", "Block")
			r.shows("Ads & Trackers are blocked. Checked first, before your 3 other rules.")
		}, `{"domain":["geosite:category-ads-all"]}`, "block"},
		{"a site through one server", func(r rulePages) {
			r.click("A website or service")
			r.write("netflix")
			r.click("Pick Netflix", "Proxy", "Server: Active one, United Kingdom now", "Use marzban 🇩🇪 Deutschland")
			r.shows("If it's removed", "Block this traffic")
		}, `{"domain":["geosite:netflix"]}`, "config:s1/c2"},
		{"a game over UDP", func(r rulePages) {
			r.click("An app", "Pick Steam", "Narrow it down…", "It uses a port")
			r.write("27015-27050")
			r.click("UDP", "Use this port")
			r.shows("AND ONLY WHEN", "Port 27015-27050", "UDP only", "+ Another port", "+ Narrow it down more")
			r.click("Proxy")
			r.shows("Steam goes through the proxy, but only on UDP ports 27015-27050. Checked first, before your 3 other rules.")
		}, `{"network":"udp","port":"27015-27050","process":["/Applications/Steam.app/"]}`, "proxy"},
		{"an address", func(r rulePages) {
			r.click("An address or port")
			r.write("10.0.0.0/8")
			r.click("Add 10.0.0.0/8", "Direct")
		}, `{"ip":["10.0.0.0/8"]}`, "direct"},
		{"a port from the same page", func(r rulePages) {
			r.click("An address or port", "A port")
			r.write("25, 465")
			r.click("Use these ports")
			r.shows("ANY OF THESE PORTS", "Port 25", "Port 465")
			r.click("Block")
		}, `{"port":"25,465"}`, "block"},
		{"all UDP", func(r rulePages) {
			r.click("An address or port", "A port", "UDP")
			r.shows("With no port, this is every UDP connection.")
			r.click("Use this port", "Block")
			r.shows("UDP", "On any port", "UDP traffic is blocked. Checked first, before your 3 other rules.")
		}, `{"network":"udp"}`, "block"},
		{"torrents", func(r rulePages) {
			r.click("Something else…", "It is a kind of traffic", "Pick BitTorrent", "Direct")
		}, `{"protocol":["bittorrent"]}`, "direct"},
		{"a device", func(r rulePages) {
			r.click("Something else…", "It comes from a device")
			r.write("192.168.1.20")
			r.click("Use this device", "Direct")
			r.shows("THIS DEVICE")
		}, `{"source":["192.168.1.20"]}`, "direct"},
		{"a port on the connecting side", func(r rulePages) {
			r.click("Something else…", "It comes from a port")
			r.write("5000-6000")
			r.click("Use this port", "Direct")
			r.shows("FROM THIS PORT")
		}, `{"sourcePort":"5000-6000"}`, "direct"},
		{"part of a name", func(r rulePages) {
			r.click("A website or service")
			r.write("bank")
			r.click("Match only part of a name, or a pattern…", "Any name with this in it. bank matches mybank.com and bank.org", "Use this", "Direct")
			r.shows("bank", "Any name with this in it")
		}, `{"domain":["keyword:bank"]}`, "direct"},
		{"a pattern", func(r rulePages) {
			r.click("A website or service", "Match only part of a name, or a pattern…", `A pattern. A regular expression, such as ^ads[0-9]+\.`, "Name or pattern")
			r.write(`^ads[0-9]{1,3}\.`)
			r.click("Use this", "Block")
		}, `{"domain":["regexp:^ads[0-9]{1,3}\\."]}`, "block"},
		{"several apps at once", func(r rulePages) {
			r.click("An app", "Tick Steam", "Tick Discord", "Done")
			r.shows("ANY OF THESE APPS", "Steam", "Discord")
			r.click("Proxy")
		}, `{"process":["/Applications/Steam.app/","/Applications/Discord.app/"]}`, "proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := openRulePages(t, (*app).newRule)
			tc.do(r)
			r.on(ruleEditPath)
			r.click("Save rule")
			r.saved(tc.match, tc.target)
		})
	}
}

// ---- a country ----

func countryPage(t *testing.T) rulePages {
	r := openRulePages(t, (*app).newRule)
	r.click("A country", "Iran")
	r.shows("WHICH PART OF IT?", "Websites and addresses", "Makes two rules, so either one counts")
	r.click("Use Iran", "Direct")
	r.shows("Iran", "Its websites and its addresses",
		"Iran's websites and addresses skip the proxy and use your normal connection. Makes two rules, checked first, before your 3 other rules.")
	return r
}

func TestACountryIsTwoRulesAddedTogether(t *testing.T) {
	r := countryPage(t)
	r.click("Save rule")
	r.on(mainPath)
	req := r.f.both
	if req == nil || !req.Prepend || len(req.Rules) != 2 || r.f.add != nil {
		t.Fatalf("sent %+v and %+v", req, r.f.add)
	}
	for i, want := range []struct{ name, match string }{
		{"iran-websites-direct", `{"domain":["geosite:category-ir"]}`},
		{"iran-direct", `{"ip":["geoip:ir"]}`},
	} {
		if got := req.Rules[i]; got.RuleTag != want.name || got.RuleJson != want.match || got.Target != "direct" {
			t.Errorf("rule %d is %q %s to %s, want %q %s", i, got.RuleTag, got.RuleJson, got.Target, want.name, want.match)
		}
		if got := r.a.rules.rules[i].RuleTag; got != want.name {
			t.Errorf("row %d is %q, want %q", i, got, want.name)
		}
	}

	// Each is a rule like any other from then on, the addresses too.
	r.a.editRule(r.a.ruleByTag("iran-direct"))
	r.settle()
	r.shows("THIS ADDRESS", "Iran", "Servers located there", "Iran")
	r.click("+ Another address")
	r.write("185.0.0.0/8")
	r.click("Add 185.0.0.0/8", "Save rule")
	if f := r.f.alter; f == nil || f.RuleTag != "iran-direct" || f.GetRuleJson() != `{"ip":["geoip:ir","185.0.0.0/8"]}` {
		t.Fatalf("saved %+v", f)
	}
}

func TestACountryKeepsWhatNarrowsItInBothRules(t *testing.T) {
	r := countryPage(t)
	r.click("Narrow it down…")
	for _, label := range []string{"It goes to a website", "It goes to an address"} {
		if _, ok := r.tt.Find(label); ok {
			t.Errorf("%q is offered beside a country", label)
		}
	}
	r.click("It comes from an app", "Pick Spotify", "Save rule")
	for i, want := range []string{`{"domain":["geosite:category-ir"],"process":["/Applications/Spotify.app/"]}`, `{"ip":["geoip:ir"],"process":["/Applications/Spotify.app/"]}`} {
		if got := r.f.both.Rules[i].RuleJson; got != want {
			t.Errorf("rule %d matches %s, want %s", i, got, want)
		}
	}
	if a, b := r.f.both.Rules[0].RuleTag, r.f.both.Rules[1].RuleTag; a == b {
		t.Errorf("both are called %q", a)
	}
}

func TestAFailedCountrySavesNeither(t *testing.T) {
	r := countryPage(t)
	r.f.err = errors.New("no")
	r.click("Save rule")
	r.on(ruleEditPath)
	if len(r.a.rules.rules) != 3 || r.a.rulePage.country != "ir" || r.a.rulePage.err == "" {
		t.Fatalf("%d rules, country %q, error %q", len(r.a.rules.rules), r.a.rulePage.country, r.a.rulePage.err)
	}
	if _, ok := r.tt.Find("Add websites"); ok {
		t.Fatal("offers the halves after another failure")
	}
}

func TestAnOlderServiceTakesACountryInHalves(t *testing.T) {
	for _, tc := range []struct{ button, first, second, note string }{
		{"Add websites", `{"domain":["geosite:category-ir"]}`, `{"ip":["geoip:ir"]}`, "The rule for Iran's websites is saved. This one adds its addresses."},
		{"Add addresses", `{"ip":["geoip:ir"]}`, `{"domain":["geosite:category-ir"]}`, "The rule for Iran's addresses is saved. This one adds its websites."},
	} {
		t.Run(tc.button, func(t *testing.T) {
			r := countryPage(t)
			r.f.older = true
			r.click("Save rule")
			r.on(ruleEditPath)
			r.shows(olderServiceText, "Add websites", "Add addresses")
			if len(r.a.rules.rules) != 3 || r.f.add != nil {
				t.Fatal("something was saved already")
			}
			r.click(tc.button)
			if r.f.add == nil || r.f.add.RuleJson != tc.first || len(r.a.rules.rules) != 4 {
				t.Fatalf("saved %+v", r.f.add)
			}
			r.on(ruleEditPath)
			r.shows(tc.note)
			first := r.f.add.RuleTag
			r.click("Save rule")
			r.saved(tc.second, "direct")
			if r.f.add.RuleTag == first {
				t.Fatalf("both are called %q", first)
			}
		})
	}
}

// ---- every condition, through an edit ----

func TestEveryConditionSurvivesAnEdit(t *testing.T) {
	const match = `{"domain":["geosite:netflix","domain:a.example","full:b.example","keyword:bank","regexp:^ads\\.","plain"],` +
		`"ip":["geoip:de","10.0.0.0/8"],"network":"tcp","port":"443,1000-2000","process":["/Applications/Steam.app/","curl","self/"],` +
		`"protocol":["tls","quic"],"source":["192.168.1.20"],"sourcePort":"5000"}`
	rule := &pb.RoutingRule{RuleTag: "all", RuleJson: match, Target: "direct"}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = append(a.rules.rules, rule)
		a.indexRules()
		a.editRule(rule)
	})
	r.tt.Resize(panelWidth, 1600) // all of it in view
	r.settle()
	r.shows("ANY OF THESE APPS", "AND ONLY WHEN", "ANY OF THESE WEBSITES", "ANY OF THESE ADDRESSES", "ANY OF THESE PORTS", "ANY OF THESE KINDS OF TRAFFIC",
		"Port 443", "TCP only", "HTTPS and most encrypted traffic", "192.168.1.20", "Port 5000", "On the connecting side")
	if r.tt.HasText("Narrow it down…") || r.tt.HasText("+ Narrow it down more") {
		t.Fatal("offers a condition when all are used")
	}
	r.click("Block", "Save rule")
	if f := r.f.alter; f == nil || f.GetRuleJson() != match || f.GetTarget() != "block" {
		t.Fatalf("saved %s\nwant  %s", f.GetRuleJson(), match)
	}

	// Each entry goes with its own button, TCP with the last port.
	r.a.editRule(r.a.ruleByTag("all"))
	r.settle()
	r.click("Remove Port 443", "Remove Port 1000-2000", "Remove 192.168.1.20", "Remove TLS", "Remove b.example", "Save rule")
	want := `{"domain":["geosite:netflix","domain:a.example","keyword:bank","regexp:^ads\\.","plain"],"ip":["geoip:de","10.0.0.0/8"],` +
		`"process":["/Applications/Steam.app/","curl","self/"],"protocol":["quic"],"sourcePort":"5000"}`
	if got := r.f.alter.GetRuleJson(); got != want {
		t.Fatalf("saved %s\nwant  %s", got, want)
	}
}

func TestEveryKindIsReachableFromSomethingElse(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	for _, k := range ruleKinds {
		if k.when == "" {
			continue // asked beside the port
		}
		r.click("Something else…", k.when)
		r.on(k.path)
		r.click("Back", "Back")
		r.on(ruleEditPath)
	}
}

// ---- changing what is there ----

func TestAnEntryOpensWhereItIsChanged(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.editRule(a.ruleByTag("r2")) })
	r.click("Change bank.test")
	r.on(ruleMatchPath)
	r.click("With its subdomains. mybank.com, and www.mybank.com", "Use this")
	r.on(ruleEditPath)
	r.click("+ Another website")
	r.write("other.test")
	r.click("Add other.test", "Save rule")
	if got := r.f.alter.GetRuleJson(); got != `{"domain":["domain:bank.test","domain:other.test"]}` {
		t.Fatalf("saved %s", got)
	}
}

func TestPortsAreChangedInTheirField(t *testing.T) {
	r := openRulePages(t, func(a *app) {
		a.newRule()
		a.rulePage.add("port", "80", "443")
		a.rulePage.values["network"] = "udp"
		a.rulePage.target = "direct"
	})
	r.click("Change Port 80")
	r.on(rulePortPath)
	if r.a.rulePage.pick.text != "80, 443" || r.a.rulePage.pick.network != "udp" {
		t.Fatalf("the field holds %q over %q", r.a.rulePage.pick.text, r.a.rulePage.pick.network)
	}
	r.click("Either", "Port")
	r.write(", 8080")
	r.click("Use these ports", "Save rule")
	r.saved(`{"port":"80,443,8080"}`, "direct")
}

// A picker opens on what the rule holds, on top and ticked.
func TestAPickerStartsWithWhatTheRuleHas(t *testing.T) {
	r := openRulePages(t, func(a *app) {
		a.newRule()
		a.rulePage.target = "direct"
		a.rulePage.add("domain", "domain:a.example", "geosite:netflix")
	})
	r.click("+ Another website")
	r.shows("PICKED", "a.example", "POPULAR", "ALL LISTS")
	if !r.tt.Checked("Tick Netflix") || !r.tt.Checked("Tick a.example") || r.tt.Checked("Tick YouTube") {
		t.Fatal("the ticks don't show what the rule has")
	}
	r.click("Tick Netflix")
	r.shows("Netflix") // it can be ticked again
	r.click("Tick YouTube", "Done", "Save rule")
	r.saved(`{"domain":["domain:a.example","geosite:youtube"]}`, "direct")
}

func TestPopularListsComeFirst(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.click("A website or service")
	y := func(text string) float32 {
		t.Helper()
		b, ok := r.tt.Find(text)
		if !ok {
			t.Fatalf("no %q: %q", text, r.tt.Texts())
		}
		return b.Y
	}
	if !(y("POPULAR") < y("Pick Ads & Trackers") && y("Pick Ads & Trackers") < y("Pick YouTube") && y("Pick YouTube") < y("ALL LISTS")) {
		t.Fatal("the lists aren't in order")
	}
}

// ---- refused fields ----

func TestARefusedFieldSaysWhyUnderItself(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  []string
		text  string
		enter bool // said only once the person is done typing
		want  string
	}{
		{"website that is an address", []string{"A website or service"}, "1.1.1.1", false, "1.1.1.1 is an address, not a website. Addresses have a page of their own."},
		{"website with a space", []string{"A website or service"}, "my_bank!.com", false, "my_bank!.com isn't a website. They look like mybank.com."},
		{"half a pattern", []string{"A website or service"}, "regexp:[", true, `This pattern isn't complete. They look like ^ads[0-9]+\.`},
		{"address that is a website", []string{"An address or port"}, "mybank.com", false, "mybank.com is a website, not an address. Websites have a page of their own."},
		{"address with a port", []string{"An address or port"}, "1.1.1.1:443", false, "Leave out the port. Use 1.1.1.1 here, and port 443 on the page for ports."},
		{"address out of range", []string{"An address or port"}, "999.1.1.1", false, "999.1.1.1 isn't an address or a range. They look like 1.1.1.1 or 10.0.0.0/8."},
		{"half an address", []string{"An address or port"}, "10.0.", true, "10.0. isn't an address or a range. They look like 1.1.1.1 or 10.0.0.0/8."},
		{"port too high", []string{"An address or port", "A port"}, "70000", false, "70000 isn't a port. They go from 1 to 65535."},
		{"range backwards", []string{"An address or port", "A port"}, "2000-1000", false, "2000-1000 ends before it starts. Put the lower port first."},
		{"half a range", []string{"An address or port", "A port"}, "1000-", true, "1000- has no end. Write a range as 1000-2000."},
		{"device by name", []string{"Something else…", "It comes from a device"}, "laptop", false, "A device is its address on your network, such as 192.168.1.20."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := openRulePages(t, (*app).newRule)
			r.click(tc.path...)
			page := r.a.path
			r.write(tc.text)
			if said := r.tt.HasText(tc.want); said == tc.enter {
				t.Fatalf("said while typing = %v: %q", said, r.tt.Texts())
			}
			r.tt.KeyPress(0, ui.KeyEnter)
			r.settle()
			r.on(page) // nothing closes on a wrong answer
			r.shows(tc.want)
			if len(r.a.rulePage.pick.text) == 0 || r.a.rulePage.answered() || len(r.a.notices) != 0 {
				t.Fatalf("text %q, values %v, toasts %q", r.a.rulePage.pick.text, r.a.rulePage.values, r.a.notices)
			}
			field, _ := r.tt.Find(r.a.pageField())
			problem, _ := r.tt.Find(tc.want)
			if field.H == 0 || problem.Y < field.Y+field.H || problem.Y > field.Y+field.H+24 {
				t.Fatalf("the reason at %+v isn't under the field at %+v", problem, field)
			}
		})
	}
}

// pageField is the placeholder of the field on the page that is open, by which a test finds it.
func (a *app) pageField() string {
	return map[string]string{"domain": "Website", "ip": "Address", "port": "Port", "source": "Device"}[a.rulePage.pick.key]
}

func TestWhatIsPastedIsReadForWhatItIs(t *testing.T) {
	for _, tc := range []struct {
		key, text string
		want      []string
		word      bool
	}{
		{"domain", "https://user@www.MyBank.com:8443/login#x", []string{"domain:mybank.com"}, false},
		{"domain", "mybank.com/login", []string{"domain:mybank.com"}, false},
		{"domain", "*.mybank.com", []string{"domain:mybank.com"}, false},
		{"domain", "www.com", []string{"domain:www.com"}, false},
		{"domain", "a.example, b.example c.example", []string{"domain:a.example", "domain:b.example", "domain:c.example"}, false},
		{"domain", "full:a.example", []string{"full:a.example"}, false},
		{"domain", "regexp:^a{1,3}$", []string{"regexp:^a{1,3}$"}, false},
		{"domain", "بانک.ایران", []string{"domain:بانک.ایران"}, false},
		{"domain", "bank", []string{"keyword:bank"}, true},
		{"domain", "iran banks", nil, true},
		{"ip", "1.1.1.1 2001:db8::/32", []string{"1.1.1.1", "2001:db8::/32"}, false},
		{"ip", "iran", nil, true},
		{"port", "80 443,1000-2000", []string{"80", "443", "1000-2000"}, false},
		{"process", `"/Applications/My App.app"`, []string{"/Applications/My App.app/"}, false},
		{"process", `C:\Games\game.exe`, []string{`C:\Games\game.exe`}, false},
		{"process", "curl", []string{"curl"}, true},
	} {
		got := readTyped(tc.key, tc.text)
		if got.problem != "" || !slices.Equal(got.values, tc.want) || got.word != tc.word {
			t.Errorf("%s %q: %+v, want %q word %v", tc.key, tc.text, got, tc.want, tc.word)
		}
	}
}

// ---- lists that aren't there ----

func TestListsThatCannotLoadDoNotBlockTheField(t *testing.T) {
	for _, tc := range []struct{ name, ask, problem, type_, add string }{
		{"websites", "A website or service", "Couldn't load the website lists. You can still type a website.", "a.example", "Add a.example"},
		{"addresses", "An address or port", "Couldn't load the address lists. You can still type an address.", "1.1.1.1", "Add 1.1.1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := openRulePages(t, (*app).newRule)
			r.a.ruleGeo = ruleGeoState{err: "x"}
			r.a.ruleGeoIP = ruleGeoState{err: "x"}
			r.click(tc.ask)
			r.shows(tc.problem, "POPULAR") // those Masir knows of
			r.write(tc.type_)
			r.click(tc.add)
			r.on(ruleEditPath)
			r.click("+ Another "+strings.TrimSuffix(tc.name, "es")+map[string]string{"websites": "e", "addresses": ""}[tc.name], "Try again")
			if r.tt.HasText(tc.problem) {
				t.Fatal("trying again didn't help")
			}
			r.shows("ALL LISTS")
		})
	}
	r := openRulePages(t, (*app).newRule)
	r.a.ruleApps = ruleAppState{loading: true}
	r.click("An app")
	r.shows("Finding your apps…")
	r.write("/usr/bin/curl")
	r.click("Add curl")
	r.on(ruleEditPath)
}

func TestEmptyGeoDataCountsAsFailed(t *testing.T) {
	a := newTestApp(ukServers()) // its daemon has no lists
	a.newRule()
	if a.ruleGeo.err == "" || a.ruleGeo.loaded || len(a.popularOptions("domain")) == 0 {
		t.Fatalf("%+v", a.ruleGeo)
	}
}

func TestGeoListsPrefetchAndOutliveAFailedRefresh(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.refreshUI()
	a.newRule()
	if !a.ruleGeo.loading || !a.ruleGeoIP.loading || !a.ruleApps.loading || len(work) != 3 {
		t.Fatalf("%d requests as the editor opens, want the apps and both lists", len(work))
	}
	a.prepareRuleGeo()
	if len(work) != 3 {
		t.Fatal("asked twice")
	}
	for _, fn := range work {
		fn()
	}
	n := len(a.ruleGeo.all)
	if n == 0 || !a.ruleGeo.loaded {
		t.Fatal("nothing loaded")
	}
	a.d = ukServers() // has none
	a.prepareRuleGeo()
	if len(a.ruleGeo.all) != n || !a.ruleGeo.loading {
		t.Fatal("asking again dropped the lists")
	}
	a.rulePage.values["domain"] = "domain:a.example"
	work[3]()
	if len(a.ruleGeo.all) != n || a.ruleGeo.err == "" || a.rulePage.values["domain"] != "domain:a.example" {
		t.Fatal("a failed refresh dropped the lists or changed the rule")
	}
}

func TestFindingLists(t *testing.T) {
	a := newTestApp(ukServers())
	a.d = ruleShotLists{a.d}
	a.prepareRuleGeo()
	for _, tc := range []struct{ key, text, first string }{
		{"domain", "iran", "category-ir"}, {"domain", "ads", "category-ads-all"}, {"domain", "Google", "google"},
		{"domain", "geosite:netflix", "netflix"}, {"domain", "netflix.com", "netflix"}, {"domain", "mybank.com", "category-bank-ir"},
		{"ip", "iran", "ir"}, {"ip", "geoip:ru", "ru"}, {"ip", "telegram", "telegram"},
	} {
		list, _ := a.findLists(tc.key, tc.text)
		if len(list) == 0 || list[0].code != tc.first {
			t.Errorf("%s %q finds %+v, want %s first", tc.key, tc.text, list, tc.first)
		}
	}
	for _, text := range []string{"", "nothing-has-this", "10.0.0.0/8"} {
		if list, _ := a.findLists("ip", text); len(list) != 0 {
			t.Errorf("%q finds %+v", text, list)
		}
	}
}

func BenchmarkFindLists(b *testing.B) {
	a := &app{rulePage: decodeRule(nil)}
	a.ruleGeo.loaded = true
	for i := range 2000 {
		a.ruleGeo.all = append(a.ruleGeo.all, geoCatalogOption("domain", fmt.Sprintf("category-list-%d", i), 100))
	}
	b.ReportAllocs()
	for i := range b.N {
		a.findLists("domain", fmt.Sprintf("list-%d", i%10))
	}
}

// ---- which server ----

func TestPickingAServerLeavesTheActiveOne(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.newRule(); a.rulePage.add("port", "443"); a.rulePage.target = "proxy" })
	before, _ := r.a.activeKey()
	r.click("Server: Active one, United Kingdom now")
	r.shows("The active one", "Follows your choice, United Kingdom now")
	if _, ok := r.tt.Find("Server group marzban"); !ok {
		t.Fatal("the subscription's group is missing")
	}
	if _, ok := r.tt.Find("Open marzban subscription"); ok {
		t.Fatal("a way out of the rule")
	}
	r.write("nothing-matches")
	r.shows("No server has this name.")
	r.click("Clear server", "Use marzban 🇩🇪 Deutschland")
	r.on(ruleEditPath)
	if after, _ := r.a.activeKey(); after != before || r.a.rulePage.target != "config:s1/c2" {
		t.Fatalf("active %v, target %q", after, r.a.rulePage.target)
	}
	r.shows("Port 443 goes through \u200eGermany. Checked first, before your 3 other rules.")

	// Trying another answer doesn't lose the server.
	r.click("Direct")
	if _, ok := r.tt.Find("If it's removed: Block this traffic"); ok {
		t.Fatal("a direct rule has a server")
	}
	r.click("Proxy")
	if r.a.rulePage.target != "config:s1/c2" {
		t.Fatalf("the server is lost: %q", r.a.rulePage.target)
	}
	r.click("If it's removed: Block this traffic", "Use the active server. It goes out like the rest of the proxy")
	r.on(ruleEditPath)
	r.click("Save rule")
	if r.f.add == nil || r.f.add.WhenMissing != pb.MissingServer_MISSING_SERVER_USE_SELECTED {
		t.Fatalf("saved %+v", r.f.add)
	}

	r = openRulePages(t, func(a *app) { a.newRule(); a.rulePage.add("port", "443"); a.rulePage.target = "config:s1/c2" })
	r.click("Server: Germany", "The active one. Follows your choice, United Kingdom now", "Save rule")
	r.saved(`{"port":"443"}`, "proxy")
	if r.f.add.WhenMissing != pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		t.Fatal("a rule without a server of its own says what happens without it")
	}
}

func TestServerGroupsFoldAndTestOnTheRulePage(t *testing.T) {
	f := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.newRule()
	a.rulePage.target = "config:s1/c1"
	a.openRulePage(ruleServerPath)
	tt := tester(a)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v: %q", err, tt.Texts())
		}
		tt.Advance(300 * time.Millisecond)
	}
	click("Collapse marzban")
	if !a.isGroupCollapsed("s1") {
		t.Fatal("the group didn't fold")
	}
	click("Expand marzban")
	a.ruleDestinationQuery = "deutschland"
	a.refreshUI()
	tt.Frame()
	click("Collapse marzban")
	if tt.HasText(ltr("Deutschland")) || a.isGroupCollapsed("s1") {
		t.Fatal("folding during a search is for that search alone")
	}
	click("Test all marzban configs")
	if len(f.requests) != 1 || len(f.requests[0].ConfigIds) != 2 {
		t.Fatalf("a group's test covers what the search left out: %v", f.requests)
	}
	click("Expand marzban")
	click("Test latency")
	if len(f.requests) != 2 || len(f.requests[1].ConfigIds) != 1 || f.requests[1].ConfigIds[0] != "c2" {
		t.Fatalf("a badge tests its own server: %v", f.requests)
	}
	if a.rulePage.target != "config:s1/c1" || a.path != ruleServerPath {
		t.Fatal("testing changed the rule")
	}
}

// Rows scroll under a group's name, which stays and shows nothing through it.
func TestServerGroupNamesPinToTheListTop(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	a := newTestApp(f)
	a.newRule()
	a.rulePage.target = "proxy"
	a.openRulePage(ruleServerPath)
	tt := tester(a)
	tt.Resize(panelWidth, a.restHeight())
	tt.Advance(300 * time.Millisecond)
	list, ok := tt.Find("Which server? choices")
	if !ok {
		t.Fatal("no list")
	}
	tt.Scroll(ui.Point{X: list.X + list.W/2, Y: list.Y + list.H/2}, 0, 400)
	tt.Advance(time.Second)
	header, ok := tt.Find("Server group marzban")
	if !ok || header.Y < list.Y-1 || header.Y+header.H > list.Y+34 {
		t.Fatalf("the group's name is at %+v, the list at %+v", header, list)
	}
	im := tt.Image()
	corner := im.At(int(list.X)+2, int(list.Y)+2)
	for x := list.X + 2; x < list.X+10; x++ {
		if im.At(int(x), int(list.Y)+2) != corner {
			t.Fatal("rows show through beside the name")
		}
	}
}

// ---- apps ----

func TestAppsFromTheSystemDialog(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.newRule(); a.rulePage.target = "proxy" })
	owner := &mygo.Window{}
	r.a.pickerParent = func() *mygo.Window { return owner }
	r.click("An app")
	r.write("/opt")
	r.a.openRuleDialog = func(opts mygo.OpenDialogOptions) ([]string, error) {
		if opts.Parent != owner || !opts.Multiple || !opts.Directory {
			t.Fatalf("options %+v", opts)
		}
		return nil, nil // cancelled
	}
	r.click("Choose a folder…")
	r.on(ruleAppPath)
	if r.a.rulePage.pick.text != "/opt" || r.a.ruleApps.picking || r.a.rulePage.answered() {
		t.Fatal("cancelling changed something")
	}
	for _, bad := range []string{"/a\nb", "/a\rb"} {
		r.a.openRuleDialog = func(mygo.OpenDialogOptions) ([]string, error) { return []string{"/Tools/Notes", bad}, nil }
		r.click("Choose a file…")
		r.on(ruleAppPath)
		r.shows(ruleAppLineBreakError)
		if r.a.rulePage.answered() {
			t.Fatal("took part of a refused choice")
		}
	}
	r.a.openRuleDialog = func(mygo.OpenDialogOptions) ([]string, error) { return []string{"/Tools/My Worker"}, nil }
	r.click("Choose a folder…")
	r.on(ruleEditPath)
	if r.a.ruleApps.err != "" {
		t.Fatalf("the refusal stays: %q", r.a.ruleApps.err)
	}
	r.a.openRuleDialog = func(mygo.OpenDialogOptions) ([]string, error) { return []string{"/Applications/Notes.app"}, nil }
	r.click("+ Another app", "Choose a file…", "Save rule")
	r.saved(`{"process":["/Tools/My Worker/","/Applications/Notes.app/"]}`, "proxy")
}

func TestAnAppWhosePathHasALineBreakIsRefused(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.a.ruleApps.all[1].Path += "\n"
	r.a.refreshUI()
	r.click("An app", "Tick Notes")
	if r.tt.Checked("Tick Notes") || r.a.rulePage.answered() {
		t.Fatal("ticked a path that doesn't fit a rule")
	}
	r.shows(ruleAppLineBreakError)
	r.click("Pick Notes")
	r.on(ruleAppPath)
}

func TestStaleAppDiscoveryCannotReplaceANewerList(t *testing.T) {
	a := newTestApp(ukServers())
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.refreshUI()
	a.newRule()
	old := work[0]
	a.newRule()
	token := a.ruleApps.session
	a.rulePage.values["process"] = "my-worker"
	old()
	if a.ruleApps.session != token || !a.ruleApps.loading || a.rulePage.values["process"] != "my-worker" {
		t.Fatal("stale discovery changed the new draft")
	}
}

func TestRunningAppsComeFirst(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.click("An app")
	running, _ := r.tt.Find("RUNNING NOW")
	all, _ := r.tt.Find("ALL APPS")
	telegram, _ := r.tt.Find("Pick Telegram")
	discord, _ := r.tt.Find("Pick Discord")
	if !(running.Y < telegram.Y && telegram.Y < all.Y && all.Y < discord.Y) {
		t.Fatalf("running %v, Telegram %v, all %v, Discord %v", running.Y, telegram.Y, all.Y, discord.Y)
	}
	r.write("note")
	if _, ok := r.tt.Find("Pick Telegram"); ok {
		t.Fatal("the search didn't narrow the list")
	}
	r.tt.KeyPress(0, ui.KeyEnter)
	r.settle()
	r.on(ruleEditPath)
	r.shows("Notes")
}

// A long list stays inside the panel, which doesn't shrink under somebody who types.
func TestAPickerKeepsItsHeightAndBuildsVisibleRows(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	for i := range 400 {
		r.a.ruleApps.all = append(r.a.ruleApps.all, ruleApp{Name: fmt.Sprintf("App %d", i), Path: fmt.Sprintf("/Applications/App%d.app/", i)}.withSearch())
	}
	r.click("An app")
	full := r.a.restHeight()
	if full != rulePickHeight {
		t.Fatalf("%v tall, want %v", full, rulePickHeight)
	}
	r.tt.Resize(panelWidth, full)
	r.settle()
	rows := 0
	for _, text := range r.tt.Texts() {
		if strings.HasPrefix(text, "Pick ") {
			rows++
		}
	}
	if rows == 0 || rows > 40 {
		t.Fatalf("built %d rows", rows)
	}
	r.write("App 399")
	if h := r.a.restHeight(); h != full {
		t.Fatalf("the panel went from %v to %v while typing", full, h)
	}
}
