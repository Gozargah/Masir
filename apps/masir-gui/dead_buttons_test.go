package main

import (
	"strings"
	"testing"
	"time"
)

// A group header that cannot open a subscription must not carry the button
// that would do it: the main list's custom group, the subscription's own
// details header, and the rule server page pass no open action.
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
	a.rulePage.target = "proxy"
	a.openRulePage(ruleServerPath)
	tt = tester(a)
	tt.Resize(float32(panelWidth), 620)
	tt.Advance(time.Second)
	if _, ok := tt.Find("Server group marzban"); !ok {
		t.Fatalf("no group header: %q", tt.Texts())
	}
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Open ") && strings.HasSuffix(s, " subscription") {
			t.Fatalf("destination group header shows %q", s)
		}
	}
}

// A rule that was removed somewhere else says so and can only be left.
func TestAGoneRuleCannotBeSaved(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.editRule(a.ruleByTag("r1")) })
	r.click("Block")
	r.a.rules.rules = r.a.rules.rules[1:]
	r.a.indexRules()
	r.a.refreshUI()
	r.settle()
	r.shows("This rule is gone. It was removed somewhere else, so there is nothing to save.")
	_, switched := r.tt.Find("Use this rule")
	_ = r.tt.Click("Save rule")
	_ = r.tt.Click("Remove rule")
	r.settle()
	if switched || r.f.alter != nil || r.a.rulePage.removing {
		t.Fatalf("switch %v, saved %v, removing %v", switched, r.f.alter, r.a.rulePage.removing)
	}
	r.click("Cancel")
	r.on(mainPath)
}

// A subscription that disappeared hides its edit button; only the explanation is left.
func TestAGoneSubscriptionHidesItsEditButton(t *testing.T) {
	a := newTestApp(ukServers())
	a.openSubscription("s1")
	tt := tester(a)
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
