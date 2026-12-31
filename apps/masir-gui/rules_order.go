package main

import (
	"context"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The order of the rules is the daemon's, and it decides where traffic goes: the first rule
// that matches wins. The rules list shows it and changes it by dragging.

func (a *app) initRuleOrder() {
	a.ruleOrder = orderedList{
		failed: "Couldn't move the rule",
		send: func(ctx context.Context, m orderMove) error {
			_, err := a.d.MoveRules(ctx, &pb.MoveRulesRequest{RuleTags: m.ids, BeforeRuleTag: m.before})
			return err
		},
		show: func(order []string) {
			a.rules.rules = arrange(a.rules.rules, order, (*pb.RoutingRule).GetRuleTag)
			a.rulesRev++
			bump(a.uiRules)
		},
		reload:      a.refreshLists,
		unsupported: func() { a.movableRules = false; bump(a.uiRules) },
	}
}

func ruleTags(rules []*pb.RoutingRule) []string {
	tags := make([]string, len(rules))
	for i, r := range rules {
		tags[i] = r.RuleTag
	}
	return tags
}

// reorderRules lets the rows of the rules list, which shows items, be dragged. Not under a
// search: the rules between two that match are not on screen, so where a drop puts a rule
// among them couldn't be seen. An older daemon moves rules only to a position, which may be
// another rule's by the time it gets there and send traffic elsewhere, so it is not offered.
func (a *app) reorderRules(p palette, items []ruleListItem) {
	a.rulesList.Reorder, a.rulesList.Lifted = nil, liftedRow(p, tw(2))
	if !a.movableRules || a.ruleQuery != "" || len(items) < 2 {
		return
	}
	tags := make([]string, len(items))
	for i, it := range items {
		tags[i] = it.rule.RuleTag
	}
	a.rulesList.Reorder = func(rows []int, to int) { a.dragOrder(&a.ruleOrder, tags, rows, to) }
}
