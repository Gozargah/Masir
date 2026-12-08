package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func rulesOnlyUI(a *app) *ui.Tester {
	return newTestUI(func() { a.rulesPanel(paletteFor()) }, panelWidth, 900)
}

// A local action that does not change the rows' shape leaves the list and its
// row nodes made; only the key function re-evaluates.
func TestLocalActionDoesNotRebuildTheRulesList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := rulesOnlyUI(a)
	tt.Frame()
	tt.Frame()
	list := a.rulesList.list
	before := tt.Stats()
	a.refreshUI()
	tt.Frame()
	if a.rulesList.list != list {
		t.Fatal("a local action rebuilt the rules list")
	}
	if made := tt.Stats().Made - before.Made; made != 0 {
		t.Fatalf("a local action made %d nodes", made)
	}
}

func TestRuleSearchStillRebuildsTheList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := rulesOnlyUI(a)
	tt.Frame()
	tt.Frame()
	list := a.rulesList.list
	a.ruleQuery = "cat1"
	a.refreshUI()
	tt.Frame()
	if a.rulesList.list == list {
		t.Fatal("the search did not rebuild the list")
	}
	if _, ok := tt.Find("cat1"); !ok {
		t.Fatalf("the search result is missing: %v", tt.Texts())
	}
}
