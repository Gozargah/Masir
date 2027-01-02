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
	if st := &a.rulePage; !editing || st.busy || st.saved || st.removed {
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
	typed := st.pick.worthKeeping()
	if !typed && !st.changed() {
		return nil
	}
	d := &rulePageState{
		rule: st.rule, original: st.original, name: st.name,
		target: st.target, pinned: st.pinned, missing: st.missing, values: maps.Clone(st.values),
		lead: st.lead, country: st.country, half: st.half,
	}
	if typed {
		d.pick = rulePickState{key: st.pick.key, text: st.pick.text}
	}
	return d
}

// worthKeeping reports whether the field of the page that was open holds something typed or
// pasted for the rule. A word it only searched with isn't.
func (pick *rulePickState) worthKeeping() bool {
	text := strings.TrimSpace(pick.text)
	switch pick.key {
	case "process":
		return strings.ContainsAny(text, `/\`)
	case "domain", "ip":
		return strings.ContainsAny(text, ".:/")
	case "port", "source", "sourcePort":
		return text != ""
	}
	return false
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
	st.name, st.target, st.pinned, st.missing, st.values = draft.name, draft.target, draft.pinned, draft.missing, draft.values
	st.lead, st.country, st.half, st.pick = draft.lead, draft.country, draft.half, draft.pick
	st.restored = true
	return st
}
