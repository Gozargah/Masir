package main

import (
	"maps"
	"strings"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The panel closes on any click outside it, and it always opens on the main page again. A
// rule takes longer to write than that, often with a look at another app for an address,
// so what was written is kept for the next time the same editor opens.

// keepRuleDraft puts aside the rule being written as the panel closes. A save or a removal
// that is still out decides for itself.
func (a *app) keepRuleDraft() {
	editing := a.path == ruleEditPath || a.ruleCovered
	a.ruleCovered = false
	if !editing || a.rulePage.busy {
		return
	}
	if draft := a.rulePage.draft(); draft != nil {
		a.ruleDraft = draft
	}
}

// draft returns what the person wrote, or nil when they changed nothing.
func (st *rulePageState) draft() *rulePageState {
	if st.invalid {
		return nil
	}
	was := decodeRule(st.rule)
	changed := st.name != was.name || st.target != was.target || st.missing != was.missing || strings.TrimSpace(st.entry) != ""
	for _, d := range ruleConditions {
		changed = changed || st.values[d.key] != was.values[d.key]
	}
	if !changed {
		return nil
	}
	return &rulePageState{
		rule: st.rule, original: st.original,
		name: st.name, target: st.target, missing: st.missing, values: maps.Clone(st.values),
		entry: st.entry, expanded: st.expanded, more: st.more, domainMode: st.domainMode, ipMode: st.ipMode,
	}
}

// takeRuleDraft returns the editor's state for r, or for a new rule when r is nil: the
// draft that was put aside for it, or else the rule as it is. A draft of a rule that has
// changed since is dropped, because saving it would undo that change.
func (a *app) takeRuleDraft(r *pb.RoutingRule) rulePageState {
	st, draft := decodeRule(r), a.ruleDraft
	if draft == nil || draft.original != st.original {
		return st
	}
	a.ruleDraft = nil
	if was := draft.rule; was.GetRuleJson() != r.GetRuleJson() || was.GetTarget() != r.GetTarget() || was.GetWhenMissing() != r.GetWhenMissing() {
		return st
	}
	st.name, st.target, st.missing, st.values = draft.name, draft.target, draft.missing, draft.values
	st.more, st.domainMode, st.ipMode = draft.more, draft.domainMode, draft.ipMode
	if strings.TrimSpace(draft.entry) != "" {
		// Text that wasn't added yet is only visible in its own open condition.
		st.entry, st.expanded = draft.entry, draft.expanded
		st.triggerReveal()
	}
	return st
}
