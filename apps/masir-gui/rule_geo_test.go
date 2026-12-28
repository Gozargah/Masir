package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
)

type geoPickerDaemon struct {
	*fakeDaemon
	calls int
	kinds []pb.GeoKind
	err   error
}

func geoPickerCategories() []*pb.GeoCategory {
	return []*pb.GeoCategory{{Code: "category-ads-all", Entries: 125000}, {Code: "ir", Entries: 12000}, {Code: "google", Entries: 1500}, {Code: "category-new-topic", Entries: 19}, {Code: "ir", Entries: 12000}}
}

func (f *geoPickerDaemon) ListGeoCategories(_ context.Context, req *pb.ListGeoCategoriesRequest, _ ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	f.calls++
	f.kinds = append(f.kinds, req.Kind)
	if req.Kind == pb.GeoKind_GEO_KIND_IP {
		return &pb.ListGeoCategoriesResponse{Categories: []*pb.GeoCategory{{Code: "ir", Entries: 200}, {Code: "private", Entries: 10}}}, f.err
	}
	return &pb.ListGeoCategoriesResponse{Categories: geoPickerCategories()}, f.err
}

func TestGeoPickerPrefetchAndSearch(t *testing.T) {
	f := &geoPickerDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.refreshUI()
	a.newRule()
	if !a.ruleGeo.loading || len(work) != 3 {
		t.Fatal("geo catalog was not prefetched alongside apps")
	}
	a.loadRuleGeo()
	if len(work) != 3 {
		t.Fatal("duplicate catalog request")
	}
	work[1]()
	if f.calls != 1 || len(a.ruleGeo.all) != 4 {
		t.Fatalf("catalog: %d calls, %d items", f.calls, len(a.ruleGeo.all))
	}
	for query, code := range map[string]string{"Iran": "ir", "geosite:ir": "ir", "ads": "category-ads-all", "Google": "google", "new topic": "category-new-topic"} {
		a.ruleGeo.query = query
		a.refreshUI()
		a.filterRuleGeo()
		if len(a.ruleGeo.filtered) == 0 || a.ruleGeo.filtered[0].code != code {
			t.Fatalf("query %q: %+v", query, a.ruleGeo.filtered)
		}
	}
	a.prepareRuleGeo()
	if len(a.ruleGeo.all) != 4 || !a.ruleGeo.loading {
		t.Fatal("revalidation discarded usable catalog")
	}
	a.rulePage = decodeRule(nil)
	a.refreshUI()
	a.rulePage.values["domain"] = "domain:new-draft.example"
	a.refreshUI()
	work[3]()
	if a.rulePage.values["domain"] != "domain:new-draft.example" {
		t.Fatal("late catalog result modified a newer draft")
	}
}

func TestGeoPickerSelectionPreservesOtherDomainMatchers(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprint(dark), func(t *testing.T) {
			a := newTestApp(ukServers())
			a.d = &geoPickerDaemon{fakeDaemon: ukServers()}
			a.refreshUI()
			a.newRule()
			a.rulePage.expanded, a.rulePage.domainMode = "domain", 0
			a.refreshUI()
			a.rulePage.values["domain"] = "domain:example.com\ngeosite:old-custom"
			a.refreshUI()
			tt := tester(a)
			tt.SetDark(dark)
			tt.Resize(float32(panelWidth), float32(620))
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()
			click := func(s string) {
				t.Helper()
				if err := tt.Click(s); err != nil {
					t.Fatal(err)
				}
				a.refreshUI()
				tt.Frame()
				a.refreshUI()
				tt.Frame()
			}
			click("Select website list category-ads-all")
			click("Search category or website…")
			tt.Type("iran")
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()
			click("Select website list ir")
			click("Clear search")
			if len(a.ruleGeo.selected) != 3 {
				t.Fatalf("missing selected categories: %+v", a.ruleGeo.filtered)
			}
			click("Select website list old-custom")
			if !strings.Contains(a.rulePage.values["domain"], "domain:example.com") || strings.Contains(a.rulePage.values["domain"], "old-custom") {
				t.Fatal("toggle altered unrelated matchers")
			}
			raw, err := a.rulePage.matchJSON()
			if err != nil || !strings.Contains(raw, "geosite:ir") || !strings.Contains(raw, "geosite:category-ads-all") {
				t.Fatalf("selection serialization: %s %v", raw, err)
			}

			panel, _ := tt.Find("Websites and domains options")
			card, _ := tt.Find("Rule conditions")
			if abs32(panel.X-card.X-1) > .5 || abs32(panel.W-card.W+2) > .5 {
				t.Fatal("category content is inset")
			}
		})
	}
}

func TestGeoPickerKeepsResultsOnRefreshError(t *testing.T) {
	f := &geoPickerDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.newRule()
	f.err = errors.New("unavailable")
	a.prepareRuleGeo()
	if len(a.ruleGeo.all) != 4 || a.ruleGeo.err == "" || a.ruleGeo.loading {
		t.Fatal("failed refresh discarded the catalog")
	}
}

func BenchmarkGeoPickerSearch(b *testing.B) {
	a := &app{rulePage: decodeRule(nil)}
	for i := range 10000 {
		a.ruleGeo.all = append(a.ruleGeo.all, geoWebsiteOption(fmt.Sprintf("category-list-%d", i), 100))
		a.refreshUI()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		a.ruleGeo.query = fmt.Sprintf("list-%d", i%10)
		a.refreshUI()
		a.filterRuleGeo()
	}
}

func TestGeoIPPickerUsesIPCatalogAndPreservesManualRanges(t *testing.T) {
	f := &geoPickerDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.newRule()
	if len(f.kinds) != 2 || f.kinds[0] != pb.GeoKind_GEO_KIND_SITE || f.kinds[1] != pb.GeoKind_GEO_KIND_IP {
		t.Fatalf("wrong catalog requests: %v", f.kinds)
	}
	a.rulePage.expanded = "ip"
	a.refreshUI()
	a.rulePage.values["domain"] = "geosite:google"
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	a.refreshUI()
	tt.Frame()
	a.refreshUI()
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		a.refreshUI()
		tt.Frame()
		a.refreshUI()
		tt.Frame()
	}
	if !tt.Focused("Search country or GeoIP category…") {
		t.Fatal("GeoIP search did not autofocus")
	}
	tt.Type("iran")
	a.refreshUI()
	tt.Frame()
	a.refreshUI()
	tt.Frame()
	if len(a.ruleGeoIP.filtered) != 1 || a.ruleGeoIP.filtered[0].code != "ir" {
		t.Fatal("country search failed")
	}
	click("Select geoip list ir")
	click("Manual")
	if !tt.Focused("IP addresses or ranges") {
		t.Fatal("manual IP input did not autofocus")
	}
	tt.Type("10.0.0.0/8")
	a.refreshUI()
	tt.Frame()
	if got := a.rulePage.values["ip"]; got != "geoip:ir\n10.0.0.0/8" {
		t.Fatalf("manual edit lost categories: %q", got)
	}
	click("GeoIP")
	click("Select geoip list ir")
	if got := a.rulePage.values["ip"]; got != "10.0.0.0/8" {
		t.Fatalf("deselection lost manual range: %q", got)
	}
	if a.rulePage.values["domain"] != "geosite:google" {
		t.Fatal("IP picker modified websites")
	}
	raw, err := a.rulePage.matchJSON()
	if err != nil || !strings.Contains(raw, `"ip":["10.0.0.0/8"]`) {
		t.Fatalf("IP serialization: %s %v", raw, err)
	}
}

func TestRulePickersShareSelectionRowStyleAndTallerHeights(t *testing.T) {
	for _, tc := range []struct {
		key, emptyLabel, optionClick, switchTab, sampleValue string
		resultsName                                          string
	}{
		{"domain", "Any website", "Select website list ir", "Domain", "domain:example.com", "Website list results"},
		{"ip", "Any IP range", "Select geoip list ir", "Manual", "10.0.0.0/8", "GeoIP list results"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			f := &geoPickerDaemon{fakeDaemon: ukServers()}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.refreshUI()
			a.newRule()
			a.rulePage.expanded = tc.key
			a.refreshUI()
			tt := tester(a)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Resize(float32(panelWidth), float32(620))
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()
			if tc.key == "ip" {
				tt.Scroll(ui.Point{X: panelWidth / 2, Y: 100}, 0, 90)
				a.refreshUI()
				tt.Frame()
			}

			results, ok := tt.Find(tc.resultsName)
			if !ok {
				t.Fatalf("missing %s", tc.resultsName)
			}
			if abs32(results.H-rulePickerListHeight) > 0.5 {
				t.Fatalf("%s height = %v, want %v", tc.resultsName, results.H, rulePickerListHeight)
			}
			if !tt.HasText(tc.emptyLabel) {
				t.Fatalf("missing empty status %q", tc.emptyLabel)
			}
			if _, ok := tt.Find("Reset to Any"); ok {
				t.Fatal("Reset to Any shown with no selection")
			}

			if err := tt.Click(tc.optionClick); err != nil {
				t.Fatal(err)
			}
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()

			sel, ok := tt.Find("1 selected")
			if !ok {
				t.Fatal("missing '1 selected' label")
			}
			reset, ok := tt.Find("Reset to Any")
			if !ok {
				t.Fatal("missing Reset to Any button")
			}
			if abs32((sel.Y+sel.H/2)-(reset.Y+reset.H/2)) > 2 || reset.X <= sel.X+sel.W {
				t.Fatalf("status row not inline like app picker: selected=%+v reset=%+v", sel, reset)
			}

			if err := tt.Click(tc.switchTab); err != nil {
				t.Fatal(err)
			}
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()
			if !tt.HasText("1 selected") {
				t.Fatalf("manual tab %q lost selection count", tc.switchTab)
			}

			if err := tt.Click("Reset to Any"); err != nil {
				t.Fatal(err)
			}
			a.refreshUI()
			tt.Frame()
			a.refreshUI()
			tt.Frame()
			if a.rulePage.values[tc.key] != "" || !tt.HasText(tc.emptyLabel) {
				t.Fatalf("reset failed: value=%q", a.rulePage.values[tc.key])
			}
			a.rulePage.values[tc.key] = tc.sampleValue
			a.refreshUI()
			tt.Frame()
			if !tt.HasText("1 selected") {
				t.Fatalf("manual entry did not update selection status for %s", tc.key)
			}
		})
	}
}

// Settings has no control for the lists; the one that looks again is beside the search.
func TestMissingGeoListsPointToRefresh(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.toggleRuleAccordion("domain")
	tt := tester(a)
	tt.Advance(time.Second)
	if !tt.HasText("No website lists installed. Try refreshing the list.") {
		t.Fatalf("texts %q", tt.Texts())
	}
	if _, ok := tt.Find("Refresh website lists"); !ok {
		t.Fatal("no refresh control")
	}
}
