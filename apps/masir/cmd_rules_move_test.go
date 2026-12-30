package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Every place gives the same order beside a daemon that moves next to a neighbour and an
// older one that only takes a position.
func TestRulesMove(t *testing.T) {
	for _, tc := range []struct{ args, move, order, says string }{
		{"c first", "c>a", "c a b d", `"c" is now #1 of 4`},
		{"c top", "c>a", "c a b d", "#1 of 4"},
		{"a last", "a>", "b c d a", "#4 of 4"},
		{"a bottom", "a>", "b c d a", "#4 of 4"},
		{"c up", "c>b", "a c b d", "#2 of 4"},
		{"b down", "b>d", "a c b d", "#3 of 4"},
		{"c down", "c>", "a b d c", "#4 of 4"},
		{"d before b", "d>b", "a d b c", "#2 of 4"},
		{"a BEFORE d", "a>d", "b c a d", "#3 of 4"},
		{"a 3", "a>d", "b c a d", "#3 of 4"},
		{"d 1", "d>a", "d a b c", "#1 of 4"},
		// Already there.
		{"a up", "a>b", "a b c d", "#1 of 4"},
		{"d down", "d>", "a b c d", "#4 of 4"},
		{"b before c", "b>c", "a b c d", "#2 of 4"},
		{"b 2", "b>c", "a b c d", "#2 of 4"},
	} {
		for _, older := range []bool{false, true} {
			f := &editRulesDaemon{rules: editRules("a", "b", "c", "d"), hasMove: !older}
			useEditRulesDaemon(t, f)
			out, err := captureCommandOutput(t, func() error {
				return executeCLI(context.Background(), append([]string{"rules", "move"}, strings.Fields(tc.args)...))
			})
			if err != nil || strings.Join(f.tags(), " ") != tc.order || !strings.Contains(out, tc.says) {
				t.Errorf("rules move %s (older %v): %v, %v, output %q", tc.args, older, f.tags(), err, out)
			}
			if !older && (!slices.Equal(f.moved, []string{tc.move}) || len(f.moves) != 0) {
				t.Errorf("rules move %s sent %q and %d positions, want %q", tc.args, f.moved, len(f.moves), tc.move)
			}
		}
	}
}

func TestRulesMoveRefusesWhatItCantDo(t *testing.T) {
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"nope", "first"}, `no rule named "nope"`},
		{[]string{"a", "before", "nope"}, `no rule named "nope"`},
		{[]string{"a", "before"}, "masir rules move " + quoteArg("a") + " before <other>"},
		{[]string{"a", "before", "a"}, "can't go before itself"},
		{[]string{"a", "9"}, "first, last, up, down, a number from 1 to 2, or before <other>"},
		{[]string{"a", "0"}, "1 to 2"},
		{[]string{"a", "first", "b"}, "takes no other rule"},
	} {
		f := &editRulesDaemon{rules: editRules("a", "b"), hasMove: true}
		useEditRulesDaemon(t, f)
		err := cmdRulesMove(args{pos: tc.args})
		if err == nil || !strings.Contains(err.Error(), tc.says) || len(f.moved) != 0 {
			t.Errorf("%q: %v, moves %q; want %q", tc.args, err, f.moved, tc.says)
		}
	}
}

// Whatever another client did since the rules were listed, a move lands next to the rule it
// names or nowhere.
func TestRulesMoveWhileTheRulesChange(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c"), hasMove: true}
	f.onMove = func(f *editRulesDaemon) { f.rules = append(editRules("new"), f.rules...) }
	useEditRulesDaemon(t, f)
	out, err := captureCommandOutput(t, func() error { return cmdRulesMove(args{pos: []string{"c", "before", "b"}}) })
	if err != nil || strings.Join(f.tags(), " ") != "new a c b" || !strings.Contains(out, `"c" is now #3 of 4.`) {
		t.Fatalf("a rule added meanwhile: %v, %v, output %q", f.tags(), err, out)
	}

	f.onMove = func(f *editRulesDaemon) { f.rules = editRules("new", "a", "c") }
	if err := cmdRulesMove(args{pos: []string{"new", "before", "b"}}); err == nil || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Fatalf("the neighbour removed meanwhile: %v", err)
	}
	f.onMove = func(f *editRulesDaemon) { f.rules = editRules("a", "c") }
	if err := cmdRulesMove(args{pos: []string{"new", "last"}}); err == nil || !strings.Contains(err.Error(), `"new" no longer exists`) {
		t.Fatalf("the rule removed meanwhile: %v", err)
	}
	if got := strings.Join(f.tags(), " "); got != "a c" || len(f.moves) != 0 {
		t.Fatalf("order = %s, moves by position %v", got, f.moves)
	}
}

// An older daemon is asked for a position, and has made the move by the time the neighbour
// turns out to be gone.
func TestRulesMoveByPositionWhileTheNeighbourGoes(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c", "d")}
	f.onMove = func(f *editRulesDaemon) { f.rules = editRules("a", "c", "d") }
	useEditRulesDaemon(t, f)
	err := cmdRulesMove(args{pos: []string{"d", "before", "b"}})
	if got := strings.Join(f.tags(), " "); got != "a d c" {
		t.Fatalf("order = %s", got)
	}
	if err == nil || strings.Contains(err.Error(), "nothing was moved") || !strings.Contains(err.Error(), `"d" may be in another place`) {
		t.Fatalf("the move was made, and it says: %v", err)
	}
}

func TestRuleMoveCompletion(t *testing.T) {
	places, _ := completeRuleMove(nil, []string{"a"}, "")
	if len(places) != 5 || !strings.HasPrefix(places[0], "first\t") || !strings.HasPrefix(places[4], "before\t") {
		t.Errorf("places = %q", places)
	}
	if more, _ := completeRuleMove(nil, []string{"a", "first"}, ""); more != nil {
		t.Errorf("after first = %q", more)
	}
	if more, _ := completeRuleMove(nil, []string{"a", "before", "b"}, ""); more != nil {
		t.Errorf("after the neighbour = %q", more)
	}
	if got := otherRules([]string{"a\t→ proxy", "ab\t→ direct"}, "a"); !slices.Equal(got, []string{"ab\t→ direct"}) {
		t.Errorf("neighbours of a = %q", got)
	}
}
