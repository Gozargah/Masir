package main

import (
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The rules list titles each row with the name the person gave the rule, not with the
// app or website it matches. Two rules for the same app stay apart in the list, and the
// name shown is the one `masir rules` and the rule editor use.
func TestRuleListTitlesRowsWithTheRulesName(t *testing.T) {
	f := ukServers()
	f.rules = []*pb.RoutingRule{
		{RuleTag: "tel-work", RuleJson: `{"process":["/opt/Telegram/Telegram"]}`, Target: "proxy"},
		{RuleTag: "tel-home", RuleJson: `{"process":["/opt/Telegram/Telegram"]}`, Target: "direct"},
		{RuleTag: "opt-telegram-telegram-proxy", RuleJson: `{"process":["/opt/Telegram/Telegram"]}`, Target: "proxy"},
	}
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	for _, name := range []string{"tel-work", "tel-home"} {
		if _, ok := tt.Find(ltr(name)); !ok {
			t.Fatalf("no row titled %q: %q", name, tt.Texts())
		}
	}
	if _, ok := tt.Find(ltr("opt-telegram-telegram-proxy")); ok {
		t.Fatalf("the suggested name is shown as a row title: %q", tt.Texts())
	}
	if !tt.HasText("Telegram") {
		t.Fatalf("a rule with the suggested name is not shown by its app: %q", tt.Texts())
	}
}
