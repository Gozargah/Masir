package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type ruleDraft struct {
	name   string
	match  ruleMatch
	target string
	index  int
	// what a pinned rule does once its proxy is gone; unspecified leaves it to the daemon
	missing pb.MissingServer
}

func cmdRulesEdit(a args) error {
	rules, err := listRules()
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return advised("There are no rules yet.", "Add one:", "masir rules add")
	}
	name := a.arg(0)
	if name == "" {
		if !ui.Interactive() {
			return fail("name the rule: masir rules edit <name>")
		}
		opts := make([]ui.Option[string], len(rules))
		for i, r := range rules {
			opts[i] = ui.Option[string]{Label: r.RuleTag, Hint: "→ " + ui.StripANSI(ruleTargetText(r, nil)), Value: r.RuleTag}
		}
		if name, err = ui.Select("Which rule?", opts, ""); err != nil {
			return err
		}
	}
	idx := slices.IndexFunc(rules, func(r *pb.RoutingRule) bool { return r.RuleTag == name })
	if idx < 0 {
		return fail("no rule named %q", name)
	}
	r := rules[idx]
	m, err := parseMatch(r.RuleJson)
	if err != nil {
		return err
	}
	orig := ruleDraft{name: r.RuleTag, match: m, target: r.Target, index: idx, missing: r.WhenMissing}
	var cachedNodes []subNodes
	var loadedNodes bool
	getNodes := func() ([]subNodes, error) {
		if !loadedNodes {
			cachedNodes = loadNodesQuiet()
			loadedNodes = true
		}
		return cachedNodes, nil
	}
	var all []subNodes
	if strings.HasPrefix(r.Target, "config:") {
		all, _ = getNodes()
	}

	if flagEdits(a) {
		draft, err := draftFromFlagsLazy(a, orig, getNodes)
		if err != nil {
			return err
		}
		if strings.HasPrefix(draft.target, "config:") {
			all, _ = getNodes()
		}
		return saveRule(orig, draft, rules, all)
	}
	if !ui.Interactive() {
		return advised("Without a terminal, changes must be passed as flags.", "See them:", "masir rules edit --help")
	}
	all, _ = getNodes()
	return editMenu(orig, rules, all)
}

func flagEdits(a args) bool {
	for _, f := range []string{"outbound", "via", "if-missing", "rename", "json", "unset"} {
		if a.has(f) {
			return true
		}
	}
	for f := range flagKeys {
		if a.has(f) {
			return true
		}
	}
	return false
}

func draftFromFlags(a args, orig ruleDraft, all []subNodes) (ruleDraft, error) {
	return draftFromFlagsLazy(a, orig, func() ([]subNodes, error) { return all, nil })
}

func draftFromFlagsLazy(a args, orig ruleDraft, getNodes func() ([]subNodes, error)) (ruleDraft, error) {
	d := orig
	d.match = orig.match.clone()
	if a.has("json") {
		m, err := parseMatch(a.str("json"))
		if err != nil {
			return d, err
		}
		d.match = m
	}
	for _, k := range a.list("unset") {
		if mapped, ok := flagKeys[k]; ok {
			k = mapped
		} else if !isMatcher(k, orig.match, d.match) {
			return d, fail("unknown matcher %q; one of: %s", k, strings.Join(orderedFlags, ", "))
		}
		delete(d.match, k)
	}
	if _, err := matchFromFlags(a, d.match, a.boolean("append", false)); err != nil {
		return d, err
	}
	if t, ok, err := targetFromFlagsLazy(a, getNodes); err != nil {
		return d, err
	} else if ok {
		d.target = t
	}
	if w, err := missingFromFlags(a, d.target); err != nil {
		return d, err
	} else if a.has("if-missing") {
		d.missing = w
	} else if !strings.HasPrefix(d.target, "config:") {
		d.missing = pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	}
	if a.has("rename") {
		d.name = a.str("rename")
	}
	return d, nil
}

// isMatcher reports whether key names something a rule can match: one the wizard knows, or
// one that a rule here has from its JSON.
func isMatcher(key string, rules ...ruleMatch) bool {
	return slices.ContainsFunc(matcherKinds, func(k matcherKind) bool { return k.key == key }) ||
		slices.ContainsFunc(rules, func(m ruleMatch) bool { _, ok := m[key]; return ok })
}

func editMenu(orig ruleDraft, rules []*pb.RoutingRule, all []subNodes) error {
	d := orig
	d.match = orig.match.clone()
	for {
		dirty := !sameDraft(orig, d)
		title := "Editing"
		if dirty {
			title = "Editing (unsaved changes)"
		}
		ui.Note(ui.Visual(draftSummary(d, len(rules), all)), title)

		opts := []ui.Option[string]{}
		if dirty {
			opts = append(opts, ui.Option[string]{Label: "Save changes", Value: "save"})
		}
		opts = append(opts,
			ui.Option[string]{Label: "What it matches", Value: "match"},
			ui.Option[string]{Label: "Where traffic goes", Value: "target"},
			ui.Option[string]{Label: "Its position", Hint: fmt.Sprintf("#%d of %d", d.index+1, len(rules)), Value: "position"},
			ui.Option[string]{Label: "Its name", Value: "name"},
			ui.Option[string]{Label: "Edit as JSON", Hint: "opens $EDITOR", Value: "json"},
			ui.Option[string]{Label: "Cancel", Value: "cancel"},
		)
		choice, err := ui.Select("What do you want to change?", opts, "")
		if err != nil {
			return err
		}
		switch choice {
		case "save":
			return saveRule(orig, d, rules, all)
		case "cancel":
			if dirty {
				discard, err := ui.Confirm("Discard your changes?", false)
				if err != nil || !discard {
					continue
				}
			}
			ui.Info("Nothing changed.")
			return nil
		case "match":
			m, err := pickMatch(d.match)
			if ui.IsCancel(err) {
				continue
			}
			if err != nil {
				return err
			}
			d.match = m
		case "target":
			t, err := pickTarget(all, d.target)
			if ui.IsCancel(err) {
				continue
			}
			if err != nil {
				return err
			}
			w, err := pickMissing(t, d.missing)
			if ui.IsCancel(err) {
				continue
			}
			if err != nil {
				return err
			}
			d.target, d.missing = t, w
		case "position":
			i, err := pickPosition(orig.name, rules)
			if ui.IsCancel(err) {
				continue
			}
			if err != nil {
				return err
			}
			d.index = i
		case "name":
			n, err := ui.Text("Rule name", d.name, validateRuleName(rules, orig.name))
			if ui.IsCancel(err) {
				continue
			}
			if err != nil {
				return err
			}
			d.name = n
		case "json":
			m, err := editJSON(d.match)
			if err != nil {
				if !cancelled(err) && !errors.Is(err, errReported) {
					cliDiagnostic("Edit rule JSON", err)
					showError(err)
				}
				continue
			}
			d.match = m
		}
	}
}

// pickPosition returns the rule's index after moving: first, last, or before another rule.
func pickPosition(origName string, rules []*pb.RoutingRule) (int, error) {
	var others []*pb.RoutingRule
	for _, r := range rules {
		if r.RuleTag != origName {
			others = append(others, r)
		}
	}
	opts := []ui.Option[int]{{Label: "First", Hint: "checked before every other rule", Value: 0}, {Label: "Last", Value: len(others)}}
	for i, r := range others {
		opts = append(opts, ui.Option[int]{Label: "Before " + r.RuleTag, Value: i})
	}
	return ui.Select("Where should it go? (top to bottom, the first match wins)", opts, -1)
}

func saveRule(orig, d ruleDraft, rules []*pb.RoutingRule, all []subNodes) error {
	origJSON, dJSON := orig.match.json(), d.match.json()
	if sameDraft(orig, d) {
		ui.Info("Nothing changed.")
		return nil
	}
	if d.name != orig.name {
		if err := validateRuleName(rules, orig.name)(d.name); err != nil {
			return err
		}
	}
	contentChanged := origJSON != dJSON || orig.target != d.target || orig.missing != d.missing || orig.name != d.name
	moving := d.index != orig.index
	var intent ruleMoveIntent
	if moving {
		// d.index was chosen against the snapshot from when the editor opened.
		// Resolve it to an anchor relative to the rule's neighbours, then check
		// against the current rules before changing anything.
		intent = moveIntent(orig.name, rules, d.index)
		current, err := listRules()
		if err != nil {
			return err
		}
		if err := checkMovePrecondition(current, orig, origJSON, intent); err != nil {
			return err
		}
	}
	label := "Moving the rule"
	if contentChanged {
		label = "Checking the rule with xray"
	}
	sp := ui.Spin(label)
	var beforeAlter []*pb.RoutingRule
	altered := false
	if contentChanged {
		if moving {
			// Re-read right before altering: the anchor can disappear or the rule
			// can change after the earlier check, and moving must not start a
			// partial edit when its destination is already gone.
			current, err := listRules()
			if err != nil {
				failWith(sp, "", err)
				return errReported
			}
			if err := checkMovePrecondition(current, orig, origJSON, intent); err != nil {
				failWith(sp, "", err)
				return errReported
			}
			beforeAlter = current
		}
		req := &pb.AlterRoutingRequest{RuleTag: orig.name, WhenMissing: d.missing}
		if dJSON != origJSON {
			req.RuleJson = &dJSON
		}
		if d.target != orig.target {
			req.Target = &d.target
		}
		if d.name != orig.name {
			req.NewRuleTag = &d.name
		}
		if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AlterRoutingResponse, error) {
			return c.AlterRouting(ctx, req)
		}); err != nil {
			if cancelled(err) {
				return err
			}
			failWith(sp, "", err)
			return errReported
		}
		altered = true
	}
	if moving {
		if err := moveRule(d.name, intent); err != nil {
			if altered {
				if rbErr := restoreAlteredRule(orig, d, origJSON, dJSON, beforeAlter); rbErr != nil {
					failWith(sp, "", fmt.Errorf("the rule was only partially updated: moving it failed (%v), and restoring its previous state failed (%v)", err, rbErr))
					return errReported
				}
				if cancelled(err) {
					return err
				}
				failWith(sp, "", fmt.Errorf("the rule wasn't moved: %v; the earlier change was undone", err))
				return errReported
			}
			if cancelled(err) {
				return err
			}
			failWith(sp, "", err)
			return errReported
		}
	}
	sp.Stop(ui.Visual(fmt.Sprintf("Rule %q updated.", d.name)))

	var diff []string
	line := func(label, before, after string) {
		if before != after {
			diff = append(diff, ui.Dim(label), ui.Red("- "+before), ui.Green("+ "+after))
		}
	}
	line("name", orig.name, d.name)
	line("goes to", ui.StripANSI(targetText(orig.target, "", false, all)), ui.StripANSI(targetText(d.target, "", false, all)))
	line("if missing", missingText(orig.missing), missingText(d.missing))
	line("position", fmt.Sprintf("#%d", orig.index+1), fmt.Sprintf("#%d", d.index+1))
	line("matches", origJSON, dJSON)
	ui.Note(ui.Visual(strings.Join(diff, "\n")), "Rule updated")
	if orig.index >= 0 && orig.index < len(rules) && !rules[orig.index].Disabled {
		starAfterRuleEdit()
	}
	return nil
}

// ruleMoveIntent is where a rule should land without depending on unrelated rules
// that were added or removed since the editor listed them.
type ruleMoveIntent struct {
	last   bool
	before string // tag of the rule this one should precede
}

// moveIntent translates a position chosen against the snapshot rules into an
// anchor among the other rules.
func moveIntent(origName string, rules []*pb.RoutingRule, index int) ruleMoveIntent {
	var others []string
	for _, r := range rules {
		if r.RuleTag != origName {
			others = append(others, r.RuleTag)
		}
	}
	if index < 0 {
		index = 0
	}
	if index >= len(others) {
		return ruleMoveIntent{last: true}
	}
	return ruleMoveIntent{before: others[index]}
}

func rulePosition(rules []*pb.RoutingRule, tag string) int {
	for i, r := range rules {
		if r.RuleTag == tag {
			return i
		}
	}
	return -1
}

// moveInsertion returns where tag must be inserted in the current rules (after
// removing it) to satisfy intent. It reports false when the anchor is gone.
func moveInsertion(rules []*pb.RoutingRule, tag string, intent ruleMoveIntent) (int, bool) {
	pos := 0
	for _, r := range rules {
		if r.RuleTag == tag {
			continue
		}
		if !intent.last && r.RuleTag == intent.before {
			return pos, true
		}
		pos++
	}
	return pos, intent.last
}

// moveSatisfied reports whether tag already sits where intent asks. anchorMissing
// distinguishes a removed anchor from a rule that has yet to be moved.
func moveSatisfied(rules []*pb.RoutingRule, tag string, intent ruleMoveIntent) (ok, anchorMissing bool) {
	pos := rulePosition(rules, tag)
	if pos < 0 {
		return false, false
	}
	if intent.last {
		return pos == len(rules)-1, false
	}
	for i, r := range rules {
		if r.RuleTag == intent.before {
			return pos == i-1, false
		}
	}
	return false, true
}

// checkMovePrecondition verifies that the rule and its destination anchor still
// match the snapshot the editor edited.
func checkMovePrecondition(current []*pb.RoutingRule, orig ruleDraft, origJSON string, intent ruleMoveIntent) error {
	pos := rulePosition(current, orig.name)
	if pos < 0 {
		return fail("rule %q no longer exists", orig.name)
	}
	if _, ok := moveInsertion(current, orig.name, intent); !ok {
		return fail("the rules changed while editing; try again")
	}
	r := current[pos]
	m, err := parseMatch(r.RuleJson)
	if err != nil || m.json() != origJSON || r.Target != orig.target || r.WhenMissing != orig.missing {
		return fail("the rule changed while editing; try again")
	}
	return nil
}

// restoreAlteredRule undoes an AlterRouting that was followed by a failed move:
// it restores the original content and name, then best-effort puts the rule back
// at its previous position relative to surviving neighbours.
func restoreAlteredRule(orig, d ruleDraft, origJSON, dJSON string, before []*pb.RoutingRule) error {
	req := &pb.AlterRoutingRequest{RuleTag: d.name, WhenMissing: orig.missing}
	if dJSON != origJSON {
		req.RuleJson = &origJSON
	}
	if d.target != orig.target {
		req.Target = &orig.target
	}
	if d.name != orig.name {
		req.NewRuleTag = &orig.name
	}
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AlterRoutingResponse, error) {
		return c.AlterRouting(ctx, req)
	}); err != nil {
		return err
	}
	return restoreRulePosition(orig.name, before)
}

// restoreRulePosition moves tag back to where it sat in before, using surviving
// neighbours rather than a possibly shifted absolute index.
func restoreRulePosition(tag string, before []*pb.RoutingRule) error {
	origPos := rulePosition(before, tag)
	if origPos < 0 {
		return nil
	}
	current, err := listRules()
	if err != nil {
		return err
	}
	curPos := rulePosition(current, tag)
	if curPos < 0 {
		return nil
	}
	desired, ok := originalInsertionIndex(current, tag, before, origPos)
	if !ok || desired == curPos {
		return nil
	}
	_, err = call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.MoveRoutingResponse, error) {
		return c.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: tag, Index: uint32(desired)})
	})
	return err
}

// originalInsertionIndex computes where tag belongs among the current rules (minus
// tag itself) to match its neighbours in before.
func originalInsertionIndex(current []*pb.RoutingRule, tag string, before []*pb.RoutingRule, origPos int) (int, bool) {
	remaining := make([]string, 0, len(current))
	for _, r := range current {
		if r.RuleTag != tag {
			remaining = append(remaining, r.RuleTag)
		}
	}
	indexOf := func(name string) int {
		for i, s := range remaining {
			if s == name {
				return i
			}
		}
		return -1
	}
	for i := origPos - 1; i >= 0; i-- {
		name := before[i].RuleTag
		if name == tag {
			continue
		}
		if p := indexOf(name); p >= 0 {
			return p + 1, true
		}
	}
	for i := origPos + 1; i < len(before); i++ {
		name := before[i].RuleTag
		if name == tag {
			continue
		}
		if p := indexOf(name); p >= 0 {
			return p, true
		}
	}
	if origPos > len(remaining) {
		origPos = len(remaining)
	}
	return origPos, true
}

// errRulesChanged is a move next to a rule that is gone.
var errRulesChanged = errors.New("the rules changed while editing; try again")

// errRulePlaceUnknown is a move by position that was made, next to a rule that is gone.
var errRulePlaceUnknown = errors.New("the rules changed during the move; check where the rule is now")

// moveRule moves tag next to the neighbour intent names. The daemon refuses, and moves
// nothing, when either is gone.
func moveRule(tag string, intent ruleMoveIntent) error {
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.MoveRulesResponse, error) {
		return c.MoveRules(ctx, &pb.MoveRulesRequest{RuleTags: []string{tag}, BeforeRuleTag: intent.before})
	})
	switch status.Code(err) {
	case codes.Unimplemented:
		return moveRuleByPosition(tag, intent)
	case codes.NotFound:
		current, err := listRules()
		if err != nil {
			return err
		}
		if rulePosition(current, tag) < 0 {
			return fmt.Errorf("rule %q no longer exists", tag)
		}
		return errRulesChanged
	}
	return err
}

// moveRuleByPosition is moveRule beside an older daemon, which only takes a position. If
// another writer changes the order between the list and the move, it recomputes the position
// and retries rather than applying the stale one.
func moveRuleByPosition(tag string, intent ruleMoveIntent) error {
	const attempts = 3
	changed := errRulesChanged
	for attempt := 0; attempt < attempts; attempt++ {
		current, err := listRules()
		if err != nil {
			return err
		}
		if rulePosition(current, tag) < 0 {
			return fmt.Errorf("rule %q no longer exists", tag)
		}
		idx, ok := moveInsertion(current, tag, intent)
		if !ok {
			return changed
		}
		if ok, missing := moveSatisfied(current, tag, intent); ok {
			return nil
		} else if missing {
			return changed
		}
		if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.MoveRoutingResponse, error) {
			return c.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: tag, Index: uint32(idx)})
		}); err != nil {
			return err
		}
		changed = errRulePlaceUnknown
		after, err := listRules()
		if err != nil {
			return err
		}
		if ok, missing := moveSatisfied(after, tag, intent); ok {
			return nil
		} else if missing {
			return changed
		}
	}
	return errors.New("the rules kept changing; try again")
}

func sameDraft(a, b ruleDraft) bool {
	return a.name == b.name && a.target == b.target && a.missing == b.missing && a.index == b.index && a.match.json() == b.match.json()
}

func draftSummary(d ruleDraft, total int, all []subNodes) string {
	rows := [][2]string{
		{"Name", d.name},
		{"Goes to", targetText(d.target, "", false, all)},
		{"Position", fmt.Sprintf("#%d of %d", d.index+1, total)},
	}
	if text := missingText(d.missing); text != "" {
		rows = append(rows, [2]string{"If missing", text})
	}
	rows = append(rows, d.match.describe()...)
	var lines []string
	w := 0
	for _, r := range rows {
		w = max(w, ui.Width(r[0]))
	}
	for _, r := range rows {
		lines = append(lines, ui.Dim(ui.Pad(r[0], w))+"  "+r[1])
	}
	return strings.Join(lines, "\n")
}

// editJSON opens the match in the person's editor and reads it back.
func editJSON(m ruleMatch) (ruleMatch, error) {
	b, _ := json.MarshalIndent(m, "", "  ")
	var out ruleMatch
	err := editText("masir-rule-*.json", string(b), func(raw string) (err error) {
		out, err = editedMatch(raw)
		return err
	})
	return out, err
}

func editedMatch(raw string) (ruleMatch, error) {
	out, err := parseMatch(raw)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"outboundTag", "balancerTag", "ruleTag"} {
		if _, ok := out[k]; ok {
			return nil, fail("%s can't be set in the JSON; use \"Where traffic goes\" or \"Its name\"", k)
		}
	}
	if len(out) == 0 {
		return nil, fail("a rule needs at least one thing to match")
	}
	return out, nil
}
