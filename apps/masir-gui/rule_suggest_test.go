package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// suggestDaemon keeps what was saved, and has the lists of the search's pictures.
type suggestDaemon struct {
	*ruleEditorDaemon
	lists []string // in place of those
	asked int
}

func (d *suggestDaemon) ListGeoCategories(ctx context.Context, r *pb.ListGeoCategoriesRequest, _ ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	d.asked++
	if d.lists == nil {
		return suggestLists{}.ListGeoCategories(ctx, r)
	}
	res := &pb.ListGeoCategoriesResponse{}
	for _, code := range d.lists {
		res.Categories = append(res.Categories, &pb.GeoCategory{Code: code, Entries: 1})
	}
	return res, nil
}

// suggestPages drives the search as a person does.
type suggestPages struct {
	rulePages
	d *suggestDaemon
}

// openSuggest opens the rules of the search's pictures, with the apps and lists loaded. setup
// changes the app before they open.
func openSuggest(t *testing.T, setup func(suggestPages)) suggestPages {
	t.Helper()
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	d := &suggestDaemon{ruleEditorDaemon: f}
	a.d = d
	suggestRules(a)
	s := suggestPages{rulePages{t, a, f, tester(a)}, d}
	if setup != nil {
		setup(s)
	}
	s.click("RULES")
	if !a.ruleApps.loading {
		suggestApps(a)
	}
	a.refreshUI()
	s.settle()
	return s
}

// field gives the keyboard back to the field, which a click on a row took.
func (s suggestPages) field() {
	s.Helper()
	if !s.tt.Focused(ruleSearchField) {
		click(s.T, s.tt, ruleSearchField)
	}
	if !s.tt.Focused(ruleSearchField) {
		s.Fatal("the field doesn't take the keyboard")
	}
}

// search puts text in the field in place of what is there.
func (s suggestPages) search(text string) {
	s.Helper()
	s.field()
	if s.a.ruleQuery != "" {
		s.tt.Key(0, ui.KeyEscape)
	}
	if text != "" {
		s.write(text)
	}
	if s.a.ruleQuery != text {
		s.Fatalf("the field has %q, want %q", s.a.ruleQuery, text)
	}
}

// found is what is under the field, top to bottom, after checking that it is on the screen in
// that order: "# A HEADING", "a rule", "a rule: its note", or "+ an offer: its second line".
func (s suggestPages) found() []string {
	s.Helper()
	var out []string
	last := float32(-1)
	for _, it := range s.a.ruleListItems() {
		shown := it.heading
		line := "# " + it.heading
		switch {
		case it.offer != nil:
			line, shown = "+ "+it.offer.title+": "+it.offer.detail, "Add a rule for "+it.offer.title+": "+it.offer.detail
		case it.rule != nil:
			line = s.a.metaFor(it.rule).info.title
			shown = ltr(line)
			if it.note != "" {
				line, shown = line+": "+it.note, it.note
			}
		}
		out = append(out, line)
		at, ok := s.tt.Find(shown)
		if n, named := s.tt.AccessByRole(ui.RoleButton, shown); named {
			at, ok = n.Bounds, true
		}
		if ok && at.Y <= last && it.rule == nil {
			s.Errorf("%q is at %.0f, over what comes before it", line, at.Y)
		} else if !ok && len(out) <= 5 {
			s.Errorf("%q isn't on the screen: %q", line, s.tt.Texts())
		}
		last = max(last, at.Y)
	}
	return out
}

func (s suggestPages) finds(text string, want ...string) {
	s.Helper()
	s.search(text)
	if got := s.found(); !slices.Equal(got, want) {
		s.Errorf("%q finds\n\t%q, want\n\t%q", text, got, want)
	}
}

const ruleSearchField = "Search or add a rule…"

const offeredTelegram = "Add a rule for Telegram: App, running"

// ---- what is found ----

func TestSearchShowsYourRulesThenRulesToAdd(t *testing.T) {
	s := openSuggest(t, nil)
	s.field()

	// A plain filter without headings when there is nothing to add.
	s.finds("league", "League of Legends")
	s.finds("spot", "# YOUR RULES", "Spotify", "# ADD A RULE", "+ Spotify: Website list", "+ Spotube: App")
	s.finds("telegram", "# NO RULE YET. ADD ONE", "+ Telegram: App, running", "+ Telegram: Website list", "+ Telegram Servers: Address list")
	s.finds("https://eu.posthog.com/login", "# YOUR RULES", "eu.posthog.com: Already covers this link", "# ADD A RULE", "+ posthog.com: Website, with all its subdomains")
	s.finds("185.143.232.0/22", "# NO RULE YET. ADD ONE", "+ 185.143.232.0/22: Address range, 1,024 addresses")
	s.finds("25", "# NO RULE YET. ADD ONE", "+ Port 25: On any address")
	s.finds("iran", "# YOUR RULES", "Iran Websites", "# ADD A RULE", "+ Iran: Address list", "+ Iran Banks: Website list")
	s.finds("telegarm", "# DID YOU MEAN", "+ Telegram: App, running", "+ Telegram: Website list", "+ Telegram Servers: Address list")
	s.finds("zarinplaza")
	s.shows("Nothing called “zarinplaza”", "For a website, type its whole address, such as zarinplaza.com.")
}

func TestSearchReadsAddressesOnceTheyAreWhole(t *testing.T) {
	s := openSuggest(t, nil)
	for _, half := range []string{"185.", "185.143", "185.143.", "185.143.232", "185.143.232.", "185.143.232.0/"} {
		s.finds(half)
		s.shows("Type the whole address")
	}
	s.finds("185.143.232.5", "# NO RULE YET. ADD ONE", "+ 185.143.232.5: One address")
	s.finds("2001:db8::/32", "# NO RULE YET. ADD ONE", "+ 2001:db8::/32: Address range")
}

func TestSearchReadsPorts(t *testing.T) {
	s := openSuggest(t, nil)
	s.finds("7", "# YOUR RULES", "site7.test", "site17.test", "# ADD A RULE", "+ Port 7: On any address")
	s.finds("65535", "# NO RULE YET. ADD ONE", "+ Port 65535: On any address")
	s.finds("port 8080", "# NO RULE YET. ADD ONE", "+ Port 8080: On any address")
	s.finds("1000-2000", "# NO RULE YET. ADD ONE", "+ Ports 1000-2000: On any address")
	for _, none := range []string{"65536", "2000-1000"} {
		s.finds(none)
	}
}

func TestSearchFindsACountryByNameAndCode(t *testing.T) {
	s := openSuggest(t, nil)
	// Somebody with neither list is offered both.
	both := []string{"# NO RULE YET. ADD ONE", "+ Russia: Address list", "+ Russia Websites: Website list", "+ Russia Banks: Website list"}
	s.finds("russia", both...)
	s.finds("ru", both...)
	s.finds("RU", both...)
	s.finds("ir", "# YOUR RULES", "Iran Websites", "# ADD A RULE", "+ Iran: Address list", "+ Iran Banks: Website list")
}

func TestSearchGuessesOnlyWhenNothingMatches(t *testing.T) {
	s := openSuggest(t, nil)
	for _, near := range []string{"telegam", "telegramm", "telegrom", "etlegram"} { // missing, extra, wrong, swapped
		s.search(near)
		if got := s.found(); len(got) != 4 || got[0] != "# DID YOU MEAN" || got[1] != "+ Telegram: App, running" {
			t.Errorf("%q finds %q", near, got)
		}
	}
	// The rule is what was meant, and the same word finds it.
	s.finds("sptify", "# DID YOU MEAN", "Spotify", "+ Spotify: Website list")
	for _, far := range []string{"telgam", "stem", "irna"} { // two letters off, and words too short to guess
		s.finds(far)
	}
}

func TestSearchOffersAtMostFourLikeliestFirst(t *testing.T) {
	s := openSuggest(t, func(s suggestPages) {
		s.d.lists = []string{"steam", "steam-cn", "steam-games", "steam-a", "steam-b", "my-steam"}
	})
	s.a.ruleApps.all = nil
	for _, v := range []struct {
		name    string
		running bool
	}{{"Steam Helper", false}, {"Steam Link", true}, {"Steam", false}} {
		s.a.ruleApps.all = append(s.a.ruleApps.all, ruleApp{Name: v.name, Path: "/Applications/" + v.name + ".app/", Running: v.running}.withSearch())
	}
	s.a.ruleApps.rev++
	s.a.refreshUI()
	s.finds("steam", "# NO RULE YET. ADD ONE", "+ Steam: App", "+ Steam: Website list", "+ Steam: Address list", "+ Steam Link: App, running")
	for _, word := range []string{"s", "st", "e", "app", "categ"} {
		s.search(word)
		if n := len(s.a.ruleFind.offers); n > maxRuleOffers {
			t.Errorf("%q has %d offers", word, n)
		}
	}
}

// What a rule has isn't offered again, by whatever name it is found.
func TestSearchOffersNothingARuleHas(t *testing.T) {
	s := openSuggest(t, func(s suggestPages) {
		s.a.rules.rules = append(s.a.rules.rules,
			&pb.RoutingRule{RuleTag: "wide", RuleJson: `{"ip":["185.143.0.0/16"]}`, Target: "direct"},
			&pb.RoutingRule{RuleTag: "games", RuleJson: `{"port":"27000-27100"}`, Target: "direct"},
			&pb.RoutingRule{RuleTag: "off", RuleJson: `{"domain":["domain:bank.test"]}`, Target: "direct", Disabled: true},
			&pb.RoutingRule{RuleTag: "off-wide", RuleJson: `{"domain":["domain:shop.test"]}`, Target: "direct", Disabled: true},
			&pb.RoutingRule{RuleTag: "half", RuleJson: `{"domain":["domain:both.test"],"port":"443"}`, Target: "direct"})
		s.a.indexRules()
	})
	s.finds("opencode.ai", "opencode.ai: Already covers this website")
	s.finds("www.opencode.ai", "opencode.ai: Already covers this website")
	s.finds("185.143.232.0/22", "185.143.0.0/16: Already covers this range")
	s.finds("185.143.232.9", "185.143.0.0/16: Already covers this address")
	s.finds("27015", s.a.metaFor(s.a.ruleByTag("games")).info.title+": Already covers this port")
	// One that is off takes nothing, and is there to be turned on.
	s.finds("bank.test", "bank.test")
	s.finds("pay.shop.test", "# NO RULE YET. ADD ONE", "+ pay.shop.test: Website, with all its subdomains")
	// One with another condition takes only part of it.
	s.search("both.test")
	if got := s.found(); len(got) != 4 || strings.Contains(got[1], "covers") || got[3] != "+ both.test: Website, with all its subdomains" {
		t.Errorf("a rule for a port of the website stands in for it: %q", got)
	}
}

func TestRuleCovers(t *testing.T) {
	for _, v := range []struct {
		rule, key, what string
		want            bool
	}{
		{`{"domain":["domain:a.com"]}`, "domain", "domain:b.a.com", true},
		{`{"domain":["domain:a.com"]}`, "domain", "domain:ba.com", false},
		{`{"domain":["full:a.com"]}`, "domain", "domain:a.com", false},
		{`{"domain":["full:a.com"]}`, "domain", hostEntry + "a.com", true},
		{`{"domain":["keyword:post"]}`, "domain", "domain:posthog.com", true},
		{`{"domain":["regexp:^eu\\."]}`, "domain", hostEntry + "eu.a.com", true},
		{`{"domain":["regexp:^eu\\."]}`, "domain", "domain:eu.a.com", false},
		{`{"domain":["geosite:google"]}`, "domain", "geosite:google", true},
		{`{"domain":["geosite:google"]}`, "domain", "domain:google.com", false},
		{`{"domain":["domain:a.com"],"network":"udp"}`, "domain", "domain:a.com", false},
		{`{"domain":["domain:a.com"],"port":"443"}`, "domain", "domain:a.com", false},
		{`{"ip":["10.0.0.0/8"]}`, "ip", "10.2.0.0/16", true},
		{`{"ip":["10.2.0.0/16"]}`, "ip", "10.0.0.0/8", false},
		{`{"ip":["10.2.0.1"]}`, "ip", "10.2.0.1/32", true},
		{`{"ip":["geoip:ir"]}`, "ip", "5.160.0.1", false},
		{`{"port":"1000-2000,3000"}`, "port", "1500-1600", true},
		{`{"port":"1000-2000,3000"}`, "port", "3000", true},
		{`{"port":"1000-2000,3000"}`, "port", "1999-2001", false},
		{`{"port":"443"}`, "ip", "443", false},
	} {
		st := decodeRule(&pb.RoutingRule{RuleTag: "r", RuleJson: v.rule, Target: "direct"})
		if got := reachOf(&st).covers(v.key, []string{v.what}); got != v.want {
			t.Errorf("%s covers %s = %v, want %v", v.rule, v.what, got, v.want)
		}
	}
	for _, v := range []struct {
		rule, app, platform string
		want                bool
	}{
		{"/Applications/A.app/", "/Applications/A.app/", "darwin", true},
		{"/Applications/", "/Applications/A.app/", "darwin", true},
		{"A", "/Applications/A.app/", "darwin", false}, // its helpers have names of their own
		{"curl", "/usr/bin/curl", "linux", true},
		{"/usr/bin/curl", "/usr/local/bin/curl", "linux", false},
		{"Chrome.exe", `C:\Apps\chrome.exe`, "windows", true},
		{"C:/Apps/", `c:\apps\chrome.exe`, "windows", true},
	} {
		if got := programCovers(v.rule, v.app, v.platform); got != v.want {
			t.Errorf("on %s %s covers %s = %v, want %v", v.platform, v.rule, v.app, got, v.want)
		}
	}
}

func TestOneLetterOff(t *testing.T) {
	for _, v := range []struct {
		x, y string
		want bool
	}{
		{"telegram", "telegram", false},
		{"telegarm", "telegram", true},
		{"telegrm", "telegram", true},
		{"telegraam", "telegram", true},
		{"telegrax", "telegram", true},
		{"xelegram", "telegram", true},
		{"telegramxy", "telegram", false},
		{"marteleg", "telegram", false},
		{"раша", "рашу", true},
	} {
		if got := oneLetterOff([]rune(v.x), []rune(v.y)); got != v.want {
			t.Errorf("%s and %s: %v, want %v", v.x, v.y, got, v.want)
		}
	}
}

func TestSearchWithoutRules(t *testing.T) {
	s := openSuggest(t, func(s suggestPages) { s.a.rules.rules = nil; s.a.indexRules() })
	s.shows("No rules configured.")
	s.search("telegram")
	s.found()
	s.search("")
	s.shows("No rules configured.")
	if s.tt.HasText("Telegram Servers") {
		t.Errorf("offers stay after the search: %q", s.tt.Texts())
	}
}

// ---- adding one ----

func TestPickingAnOfferAsksWhereItGoes(t *testing.T) {
	s := openSuggest(t, nil)
	s.search("telegram")
	if s.tt.HasText("Send to Proxy") {
		t.Fatal("it asks before one is picked")
	}
	s.click(offeredTelegram)
	s.shows("Send this app's traffic to", "Send to Proxy", "Send to Direct", "Send to Block", "A server, or more conditions", "Telegram Servers")
	if s.f.add != nil {
		t.Fatalf("picking saved %v", s.f.add)
	}
	// One is open at a time, and a second click folds it.
	s.click("Add a rule for Telegram: Website list")
	s.shows("Send these websites' traffic to")
	if s.tt.HasText("Send this app's traffic to") {
		t.Error("two offers are open")
	}
	s.click("Add a rule for Telegram: Website list")
	if s.tt.HasText("Send to Proxy") {
		t.Errorf("it stays open: %q", s.tt.Texts())
	}
}

func TestADestinationMakesTheRule(t *testing.T) {
	for _, v := range []struct{ text, offer, to, match, target, name string }{
		{"telegram", offeredTelegram, "Direct", `{"process":["/Applications/Telegram.app/"]}`, "direct", "telegram-direct"},
		{"telegram", "Add a rule for Telegram: Website list", "Proxy", `{"domain":["geosite:telegram"]}`, "proxy", ""},
		{"telegram", "Add a rule for Telegram Servers: Address list", "Block", `{"ip":["geoip:telegram"]}`, "block", ""},
		{"https://eu.posthog.com/login", "Add a rule for posthog.com: Website, with all its subdomains", "Proxy", `{"domain":["domain:posthog.com"]}`, "proxy", "posthog-com-proxy"},
		{"185.143.232.0/22", "Add a rule for 185.143.232.0/22: Address range, 1,024 addresses", "Direct", `{"ip":["185.143.232.0/22"]}`, "direct", ""},
		{"25", "Add a rule for Port 25: On any address", "Block", `{"port":"25"}`, "block", ""},
		{"iran", "Add a rule for Iran: Address list", "Direct", `{"ip":["geoip:ir"]}`, "direct", ""},
	} {
		s := openSuggest(t, nil)
		before := len(s.a.rules.rules)
		s.search(v.text)
		s.click(v.offer, "Send to "+v.to)
		s.saved(v.match, v.target)
		if v.name != "" && s.f.add.RuleTag != v.name {
			t.Errorf("%s is named %q, want %q", v.offer, s.f.add.RuleTag, v.name)
		}
		if s.f.both != nil || len(s.a.rules.rules) != before+1 {
			t.Errorf("%s made %d rules", v.offer, len(s.a.rules.rules)-before)
		}
		// The field is empty, the list whole, and the new rule in view at its top.
		if s.a.ruleQuery != "" || len(s.a.ruleItems) != before+1 || ruleItemKey(s.a.ruleItems[0]) != "r:"+s.f.add.RuleTag {
			t.Errorf("after %s: query %q, %d rows", v.offer, s.a.ruleQuery, len(s.a.ruleItems))
		}
		s.shows(ltr(s.a.metaFor(s.a.rules.rules[0]).info.title))
		if len(s.a.notices) != 0 {
			t.Errorf("a notice says what the row does")
		}
	}
}

func TestTheNewRowIsLitForASecond(t *testing.T) {
	s := openSuggest(t, nil)
	s.search("telegram")
	s.click(offeredTelegram)
	if err := s.tt.Click("Send to Direct"); err != nil {
		t.Fatal(err)
	}
	tag := s.f.add.RuleTag
	row := func() [3]uint32 {
		at, ok := s.tt.Find(ltr("Telegram"))
		if !ok {
			t.Fatalf("no new row: %q", s.tt.Texts())
		}
		r, g, b, _ := s.tt.Image().At(int(at.X+at.W)+20, int(at.Y+at.H/2)).RGBA()
		return [3]uint32{r, g, b}
	}
	s.tt.Advance(100 * time.Millisecond)
	lit := row()
	if s.a.ruleFind.added != tag {
		t.Fatalf("lit is %q, want %q", s.a.ruleFind.added, tag)
	}
	s.tt.Advance(1100 * time.Millisecond)
	if plain := row(); s.a.ruleFind.added != "" || lit == plain {
		t.Fatalf("lit %v, a second later %v and still %q", lit, plain, s.a.ruleFind.added)
	}
}

func TestAFailureStaysUnderTheOffer(t *testing.T) {
	s := openSuggest(t, nil)
	s.f.err = errors.New("no")
	s.search("telegram")
	s.click(offeredTelegram, "Send to Proxy")
	failure := s.a.ruleFind.err
	if failure == "" || s.a.ruleQuery != "telegram" || len(s.a.notices) != 0 {
		t.Fatalf("err %q, query %q", failure, s.a.ruleQuery)
	}
	s.shows(failure, "Send to Proxy")
	s.f.err = nil
	s.click("Send to Proxy")
	s.saved(`{"process":["/Applications/Telegram.app/"]}`, "proxy")
}

// An answer that comes after the person moved on doesn't touch what they type now, and a
// failure is said where they are.
func TestALateAnswerLeavesANewSearchAlone(t *testing.T) {
	for _, fails := range []bool{false, true} {
		s := openSuggest(t, nil)
		s.search("telegram")
		s.click(offeredTelegram)
		release := held(s.a)
		s.click("Send to Proxy")
		s.click("Send to Direct") // one request at a time
		s.search("spot")
		if fails {
			s.f.err = errors.New("no")
		}
		release()
		s.settle()
		if s.a.ruleQuery != "spot" || s.f.add.Target != "proxy" || s.a.ruleFind.err != "" {
			t.Fatalf("query %q, to %s, err %q", s.a.ruleQuery, s.f.add.Target, s.a.ruleFind.err)
		}
		if (len(s.a.notices) == 1) != fails {
			t.Fatalf("failed %v: %d notices", fails, len(s.a.notices))
		}
	}
}

func TestMoreConditionsOpensTheEditorWithTheOffer(t *testing.T) {
	for _, v := range []struct {
		text, offer, more, key, value string
	}{
		{"telegram", offeredTelegram, "", "process", "/Applications/Telegram.app/"},
		{"telegram", "Add a rule for Telegram: Website list", "", "domain", "geosite:telegram"},
		{"telegram", "Add a rule for Telegram Servers: Address list", "", "ip", "geoip:telegram"},
		{"netflix.com", "Add a rule for netflix.com: Website, with all its subdomains", "", "domain", "domain:netflix.com"},
		{"10.0.0.0/8", "Add a rule for 10.0.0.0/8: Address range, 16,777,216 addresses", "", "ip", "10.0.0.0/8"},
		{"1000-2000", "Add a rule for Ports 1000-2000: On any address", "", "port", "1000-2000"},
		{"iran", "Add a rule for Iran: Address list", "", "ip", "geoip:ir"},
		{"russia", "Add a rule for Russia: Address list", "Websites and addresses, a server, or more", "", ""},
	} {
		s := openSuggest(t, nil)
		s.search(v.text)
		more := v.more
		if more == "" {
			more = "A server, or more conditions"
		}
		s.click(v.offer, more)
		s.on(ruleEditPath)
		st := &s.a.rulePage
		if st.original != "" || st.target != "" {
			t.Errorf("%s: an answer nobody gave: %q", v.offer, st.target)
		}
		if v.key == "" {
			if st.country != "ru" {
				t.Errorf("%s: country %q", v.offer, st.country)
			}
			continue
		}
		if got := st.entriesFor(v.key); !slices.Equal(got, []string{v.value}) {
			t.Errorf("%s: the editor has %q, want %q", v.offer, got, v.value)
		}
	}
}

// ---- lists on their way ----

func TestListsJoinWhatIsTyped(t *testing.T) {
	var release func()
	s := openSuggest(t, func(s suggestPages) { release = held(s.a) })
	a := s.a
	if !a.ruleApps.loading || !a.ruleGeo.loading {
		t.Fatal("opening the rules asked for nothing")
	}
	s.search("terminal")
	s.shows("Looking through your apps and lists…")
	// Yours, what is typed in full and the lists Masir knows of have to wait for nothing.
	s.finds("league", "League of Legends")
	s.finds("telegram", "# NO RULE YET. ADD ONE", "+ Telegram: Website list", "+ Telegram Servers: Address list")
	s.finds("example.com", "# NO RULE YET. ADD ONE", "+ example.com: Website, with all its subdomains")
	s.search("telegram")

	release()
	suggestApps(a)
	app := a.ruleApps.all
	a.ruleApps.all, a.ruleApps.loading = nil, true // the lists came first
	a.refreshUI()
	s.settle()
	want := []string{"# NO RULE YET. ADD ONE", "+ Telegram: Website list", "+ Telegram Servers: Address list"}
	if got := s.found(); !slices.Equal(got, want) {
		t.Fatalf("without the apps: %q", got)
	}
	s.click("Add a rule for Telegram: Website list")
	at, _ := s.tt.Find("Send to Proxy")

	a.ruleApps = ruleAppState{all: app, rev: a.ruleApps.rev + 1}
	a.refreshUI()
	s.tt.Frame() // no frame has it anywhere else
	if now, ok := s.tt.Find("Send to Proxy"); !ok || now != at {
		t.Fatalf("what was picked went from %v to %v", at, now)
	}
	s.settle()
	if got := s.found(); !slices.Equal(got, append(want, "+ Telegram: App, running")) {
		t.Fatalf("with them: %q", got)
	}
	if now, ok := s.tt.Find("Send to Proxy"); !ok || now != at {
		t.Fatalf("what was picked moved from %v to %v", at, now)
	}
	// With a new word the likeliest is first again.
	s.search("telegra")
	if got := s.found(); got[1] != "+ Telegram: App, running" {
		t.Fatalf("typed again: %q", got)
	}
}

func TestTheRulesLoadTheListsAsTheyOpen(t *testing.T) {
	s := openSuggest(t, nil)
	if s.d.asked != 2 {
		t.Fatalf("%d requests for lists, want one a kind", s.d.asked)
	}
	s.search("telegram")
	s.search("youtube")
	s.click("RULES")
	s.click("RULES")
	if s.d.asked != 2 {
		t.Errorf("%d requests after typing and opening again at once", s.d.asked)
	}
	s.click("RULES")
	nowTime = func() time.Time { return time.Now().Add(2 * ruleCatalogAge) }
	s.click("RULES")
	if s.d.asked != 4 {
		t.Errorf("%d requests after a while, want them asked again", s.d.asked)
	}
}

// ---- the window ----

// The window keeps its height while somebody types, picks and saves: only a short list grows,
// once, to have room for what the search finds.
func TestTheWindowKeepsItsHeightUnderASearch(t *testing.T) {
	for _, n := range []int{24, 3} {
		t.Run(fmt.Sprint(n, " rules"), func(t *testing.T) {
			s := openSuggest(t, func(s suggestPages) {
				s.a.rules.rules = s.a.rules.rules[:n]
				s.a.indexRules()
			})
			a, tt := s.a, s.tt
			a.motion.instant = false
			a.refreshUI()
			tt.Advance(time.Second)
			rest := a.mainHeight
			var asked []float32
			a.askedHeight = rest
			a.onHeight = func(h float32) { asked = append(asked, h); tt.Resize(panelWidth, h) }
			step := func(what string, do func()) {
				t.Helper()
				do()
				for range 60 {
					tt.Frame()
				}
				if n == 24 && (len(asked) > 0 || a.mainHeight != rest) {
					t.Fatalf("%s: the window went %v, the page is %v, was %v", what, asked, a.mainHeight, rest)
				}
			}
			for _, letter := range "telegram" {
				step("typing "+string(letter), func() { tt.Type(string(letter)) })
			}
			full := a.mainHeight
			if n == 3 && (len(asked) != 1 || full <= rest || asked[0] != full) {
				t.Fatalf("a short list went %v, to %v", asked, full)
			}
			step("picking", func() { click(t, tt, offeredTelegram) })
			step("typing more", func() { s.field(); tt.Type("x") })
			step("nothing found", func() { tt.Type("yz") })
			step("clearing", func() { tt.Key(0, ui.KeyEscape) })
			if n == 3 && a.mainHeight != rest {
				t.Fatalf("cleared, the page is %v, was %v", a.mainHeight, rest)
			}
			step("searching again", func() { tt.Type("telegram") })
			if a.mainHeight != full {
				t.Fatalf("the page is %v, was %v", a.mainHeight, full)
			}
			step("picking again", func() { click(t, tt, offeredTelegram) })
			if n == 3 && len(asked) != 3 {
				t.Fatalf("a short list went %v", asked)
			}
			step("saving", func() { click(t, tt, "Send to Direct") })
		})
	}
}

// The last offer unfolds over "Everything else", not behind it.
func TestTheLastOfferUnfoldsInView(t *testing.T) {
	s := openSuggest(t, func(s suggestPages) {
		for i := range 3 {
			s.a.rules.rules = append(s.a.rules.rules, &pb.RoutingRule{RuleTag: fmt.Sprint("t", i), RuleJson: fmt.Sprintf(`{"domain":["domain:telegram%d.test"]}`, i), Target: "direct"})
		}
		s.a.indexRules()
	})
	s.a.motion.instant = false
	s.a.refreshUI()
	s.search("telegram")
	const last = "Add a rule for Telegram Servers: Address list"
	s.a.rulesList.ScrollToEnd()
	s.settle()
	at, ok := s.tt.AccessByRole(ui.RoleButton, last)
	if !ok {
		t.Fatalf("no last offer: %q", s.tt.Texts())
	}
	s.tt.ClickAt(ui.Point{X: at.Bounds.X + 60, Y: at.Bounds.Y + 20})
	s.tt.Advance(time.Second)
	rest, _ := s.tt.AccessByRole(ui.RoleButton, "Everything else: Proxy")
	more, ok := s.tt.AccessByRole(ui.RoleButton, "A server, or more conditions")
	if !ok || more.Bounds.Y+more.Bounds.H > rest.Bounds.Y {
		t.Fatalf("the choices end at %v, and the rules at %v", more.Bounds, rest.Bounds)
	}
}

func TestNoRuleIsDraggedUnderASearch(t *testing.T) {
	s := openSuggest(t, nil)
	s.a.movableRules = true
	s.a.refreshUI()
	s.settle()
	if s.a.rulesList.Reorder == nil {
		t.Fatal("the whole list can't be reordered")
	}
	s.search("telegram")
	if s.a.rulesList.Reorder != nil {
		t.Fatal("rows can be dragged under a search")
	}
}

// ---- the work ----

// With many lists, apps and rules a frame searches nothing, a keystroke searches once, and
// only the rows in view are built.
func TestASearchWorksOncePerLetter(t *testing.T) {
	s := openSuggest(t, func(s suggestPages) {
		for i := range 2000 {
			s.d.lists = append(s.d.lists, fmt.Sprintf("list-%d", i))
		}
		s.a.rules.rules = manyRules(500)
		s.a.indexRules()
	})
	s.a.ruleApps.all = nil
	for i := range 300 {
		s.a.ruleApps.all = append(s.a.ruleApps.all, ruleApp{Name: fmt.Sprintf("List App %d", i), Path: fmt.Sprintf("/Applications/%d.app/", i), Running: i%9 == 0}.withSearch())
	}
	s.a.ruleApps.rev++
	s.a.refreshUI()
	s.settle()
	st := &s.a.ruleFind
	for _, letter := range "list" {
		before := st.runs
		s.tt.Type(string(letter))
		if n := st.runs - before; n != 1 {
			t.Fatalf("%q: %d searches for a letter", letter, n)
		}
		if len(st.offers) > maxRuleOffers {
			t.Fatalf("%d offers", len(st.offers))
		}
	}
	runs, rev := st.runs, st.rev
	for i := range 50 {
		s.tt.MoveTo(ui.Point{X: 100, Y: 180 + float32(i*4)})
		s.tt.Frame()
	}
	if st.runs != runs || st.rev != rev {
		t.Fatalf("%d searches in 50 frames", st.runs-runs)
	}
	s.search("site") // 125 of the rules
	if n := len(s.a.ruleItems); n < 125 {
		t.Fatalf("%d rows", n)
	}
	shown := 0
	for i := range 500 {
		if s.tt.HasText(ltr(fmt.Sprintf("site%d.test", i))) {
			shown++
		}
	}
	if shown == 0 || shown > 30 {
		t.Fatalf("%d rows were built", shown)
	}
}

func BenchmarkRuleSearch(b *testing.B) {
	d := &suggestDaemon{ruleEditorDaemon: &ruleEditorDaemon{fakeDaemon: ukServers()}}
	for i := range 2000 {
		d.lists = append(d.lists, fmt.Sprintf("list-%d", i))
	}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.rules.rules = manyRules(500)
	a.indexRules()
	a.prepareRuleGeo()
	for i := range 300 {
		a.ruleApps.all = append(a.ruleApps.all, ruleApp{Name: fmt.Sprintf("List App %d", i), Path: fmt.Sprintf("/Applications/%d.app/", i)}.withSearch())
	}
	for _, text := range []string{"list", "zarinplaza", "185.143.232.0/22"} {
		b.Run(text, func(b *testing.B) {
			for range b.N {
				a.ruleQuery = text
				a.ruleFinds()
				a.ruleQuery = ""
				a.ruleFinds()
			}
		})
	}
}

// ---- the keyboard ----

func TestTheSearchIsDrivenByTheKeyboard(t *testing.T) {
	s := openSuggest(t, nil)
	key := func(keys ...ui.Key) {
		for _, k := range keys {
			s.tt.Key(0, k)
		}
		s.settle()
	}
	s.search("telegram")
	key(ui.KeyEnter)
	if s.a.ruleFind.picked != "" || s.f.add != nil {
		t.Fatal("Enter picked something nobody pointed at")
	}
	key(ui.KeyDown, ui.KeyEnter)
	s.shows("Send this app's traffic to")
	key(ui.KeyEnter) // folds it again
	if s.a.ruleFind.picked != "" || s.f.add != nil {
		t.Fatal("Enter made a rule with no destination")
	}
	key(ui.KeyEnter, ui.KeyRight, ui.KeyRight, ui.KeyRight, ui.KeyLeft, ui.KeyEnter)
	s.saved(`{"process":["/Applications/Telegram.app/"]}`, "direct")
	if !s.tt.Focused("Search or add a rule…") {
		t.Error("the field lost the keyboard")
	}

	s.search("spot")
	key(ui.KeyDown, ui.KeyEnter)
	s.on(ruleEditPath)
	if st := &s.a.rulePage; st.original != "spotify-proxy" {
		t.Error("Enter on a rule doesn't open it")
	}
}
