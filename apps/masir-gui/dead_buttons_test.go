package main

import (
	"strings"
	"testing"
	"time"
)

// A group header that cannot open a subscription must not carry the button
// that would do it: the main list's custom group, the subscription's own
// details header, and the rule destination picker pass no open action.
func TestGroupHeadersWithoutAnOpenActionHaveNoButton(t *testing.T) {
	a := newTestApp(ukServers())
	a.openSubscription("s1")
	tt := tester(a)
	tt.Resize(float32(panelWidth), 620)
	tt.Advance(time.Second)
	if _, ok := tt.Find("Open marzban subscription"); ok {
		t.Fatal("the subscription's own details header shows an open button")
	}

	a = newTestApp(ukServers())
	a.newRule()
	tt = tester(a)
	tt.Resize(float32(panelWidth), 620)
	tt.Advance(time.Second)
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(500 * time.Millisecond)
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Open ") && strings.HasSuffix(s, " subscription") {
			t.Fatalf("destination group header shows %q", s)
		}
	}
}

// A rule or subscription that disappeared hides its edit button; only the
// explanation is left.
func TestGoneEntitiesHideTheirEditButtons(t *testing.T) {
	a := newTestApp(ukServers())
	a.openRule(a.rules.rules[0])
	tt := tester(a)
	tt.Advance(time.Second)
	if _, ok := tt.Find("Edit rule"); !ok {
		t.Fatal("the rule has no edit button")
	}
	a.rulePage.original = "missing"
	a.refreshUI()
	tt.Frame()
	if _, ok := tt.Find("Edit rule"); ok {
		t.Fatal("a missing rule still shows its edit button")
	}
	if !tt.HasText("This rule is no longer available.") {
		t.Fatal("missing the rule gone message")
	}

	a = newTestApp(ukServers())
	a.openSubscription("s1")
	tt = tester(a)
	tt.Advance(time.Second)
	if _, ok := tt.Find("Edit subscription"); !ok {
		t.Fatal("the subscription has no edit button")
	}
	a.subscriptionPage.id = "missing"
	a.refreshUI()
	tt.Frame()
	if _, ok := tt.Find("Edit subscription"); ok {
		t.Fatal("a missing subscription still shows its edit button")
	}
}
