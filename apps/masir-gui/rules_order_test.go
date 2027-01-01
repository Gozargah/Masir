package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ruleOrderDaemon moves rules next to a neighbour, as the daemon does since MoveRules.
type ruleOrderDaemon struct {
	*fakeDaemon
	refuse     error
	loseAnswer bool     // a removal is made, and its answer doesn't arrive
	moves      []string // "tags>before"
}

func (d *ruleOrderDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{Rules: slices.Clone(d.rules), SupportsMovingRules: true}, nil
}

func (d *ruleOrderDaemon) MoveRules(_ context.Context, r *pb.MoveRulesRequest, _ ...grpc.CallOption) (*pb.MoveRulesResponse, error) {
	d.moves = append(d.moves, strings.Join(r.RuleTags, ",")+">"+r.BeforeRuleTag)
	if d.refuse != nil {
		return nil, d.refuse
	}
	order := ruleTags(d.rules)
	for _, tag := range append(slices.Clone(r.RuleTags), r.BeforeRuleTag) {
		if tag != "" && !slices.Contains(order, tag) {
			return nil, status.Errorf(codes.NotFound, "move rules: %q: not found", tag)
		}
	}
	d.rules = arrange(d.rules, orderMove{r.RuleTags, r.BeforeRuleTag}.apply(order), (*pb.RoutingRule).GetRuleTag)
	return &pb.MoveRulesResponse{}, nil
}

func (d *ruleOrderDaemon) RemoveRouting(_ context.Context, r *pb.RemoveRoutingRequest, _ ...grpc.CallOption) (*pb.RemoveRoutingResponse, error) {
	if d.failRemove != nil {
		return nil, d.failRemove
	}
	d.rules = slices.DeleteFunc(slices.Clone(d.rules), func(rule *pb.RoutingRule) bool { return rule.RuleTag == r.RuleTag })
	if d.loseAnswer {
		return nil, errFake
	}
	return &pb.RemoveRoutingResponse{}, nil
}

func (d *ruleOrderDaemon) AlterRouting(_ context.Context, r *pb.AlterRoutingRequest, _ ...grpc.CallOption) (*pb.AlterRoutingResponse, error) {
	d.rules = slices.Clone(d.rules)
	i := slices.IndexFunc(d.rules, func(rule *pb.RoutingRule) bool { return rule.RuleTag == r.RuleTag })
	d.rules[i] = &pb.RoutingRule{RuleTag: r.GetNewRuleTag(), RuleJson: r.GetRuleJson(), Target: r.GetTarget()}
	return &pb.AlterRoutingResponse{}, nil
}

// orderedRules has a rule of every kind, the kinds mixed, and shows them.
func orderedRules(t *testing.T, rules ...*pb.RoutingRule) (*app, *ruleOrderDaemon, *ui.Tester) {
	t.Helper()
	f := ukServers()
	f.rules = rules
	if len(rules) == 0 {
		f.rules = []*pb.RoutingRule{
			{RuleTag: "ports", RuleJson: `{"port":["25"]}`, Target: "block"},
			{RuleTag: "bank", RuleJson: `{"domain":["full:bank.test"]}`, Target: "direct"},
			{RuleTag: "music", RuleJson: `{"process":["/Applications/Spotify.app/"]}`, Target: "proxy", Disabled: true},
			{RuleTag: "iran", RuleJson: `{"ip":["geoip:ir"]}`, Target: "direct"},
			{RuleTag: "shop", RuleJson: `{"domain":["full:shop.test"]}`, Target: "proxy"},
		}
	}
	d := &ruleOrderDaemon{fakeDaemon: f}
	a := newTestApp(f)
	a.d = d
	a.refreshLists()
	tt := tester(a)
	click(t, tt, "RULES")
	return a, d, tt
}

func shownRules(a *app) string { return strings.Join(ruleTags(a.rules.rules), " ") }

// listed are the rules on screen, from top to bottom.
func listed(t *testing.T, a *app, tt *ui.Tester) []string {
	t.Helper()
	var out []string
	var last float32
	for _, it := range a.ruleItems {
		title := ltr(a.metaFor(it.rule).info.title)
		row, ok := tt.Find(title)
		if !ok {
			t.Fatalf("%s isn't shown: %q", title, tt.Texts())
		}
		if row.Y <= last {
			t.Fatalf("%s is above the rule before it", title)
		}
		last = row.Y
		out = append(out, it.rule.RuleTag)
	}
	return out
}

func TestRulesAreOneListInTheOrderTheyAreChecked(t *testing.T) {
	a, _, tt := orderedRules(t)
	if want := []string{"ports", "bank", "music", "iran", "shop"}; !reflect.DeepEqual(listed(t, a, tt), want) {
		t.Fatalf("rows = %q", listed(t, a, tt))
	}
	// What no rule matched comes after the last rule, and no row has a number.
	rest, ok := tt.Find("Everything else")
	if last, _ := tt.Find(ltr("shop.test")); !ok || rest.Y < last.Y+last.H {
		t.Fatalf("everything else is at %v, the last rule at %v: %q", rest, last, tt.Texts())
	}
	if slices.Contains(tt.Texts(), "1") {
		t.Fatalf("a row has a number: %q", tt.Texts())
	}
	// A country's addresses are told from its websites without a section title.
	if !tt.HasText("· IPs") {
		t.Fatalf("texts = %q", tt.Texts())
	}

	// A search keeps the order, and offers no drag.
	a.ruleQuery = "test"
	a.refreshUI()
	tt.Advance(time.Second)
	if want := []string{"bank", "shop"}; !reflect.DeepEqual(listed(t, a, tt), want) {
		t.Fatalf("under a search the rows = %q", listed(t, a, tt))
	}
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if shownRules(a) != "ports bank music iran shop" {
		t.Fatalf("a drag under a search gave %s", shownRules(a))
	}
}

func TestDraggingARule(t *testing.T) {
	a, d, tt := orderedRules(t)
	a.toggleFavourite(serverKey{"s1", "c2"})
	active, _ := a.activeKey()
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if want := []string{"ports", "shop", "bank", "music", "iran"}; !reflect.DeepEqual(listed(t, a, tt), want) {
		t.Fatalf("rows = %q", listed(t, a, tt))
	}
	// A rule that is off moves like any other, here to the end.
	dragOnto(t, tt, ltr("Spotify"), ltr("Iran"), true)
	if want := []string{"shop>bank", "music>"}; !reflect.DeepEqual(d.moves, want) || shownRules(a) != "ports shop bank iran music" {
		t.Fatalf("moves = %q, order %s", d.moves, shownRules(a))
	}
	dragOnto(t, tt, ltr("bank.test"), ltr("shop.test"), true) // where it is
	if len(d.moves) != 2 || a.path != mainPath || a.menu.open || len(a.notices) != 0 {
		t.Fatalf("moves %q, page %s, menu %v, notices %q", d.moves, a.path, a.menu.open, a.notices)
	}
	if now, _ := a.activeKey(); now != active || !a.isFavourite(serverKey{"s1", "c2"}) || !a.ruleByTag("music").Disabled {
		t.Fatal("the move changed the selection, a favourite or a rule")
	}
}

// The menu of a row has what it had, and no moves.
func TestARuleKeepsItsMenu(t *testing.T) {
	a, _, tt := orderedRules(t)
	at := rectOf(t, tt, ltr("bank.test")).Center()
	tt.RightClickAt(at)
	tt.Advance(time.Second)
	if !a.menu.open || a.menu.tag != "bank" || abs32(a.menu.x-at.X) > 1 || abs32(a.menu.y-at.Y) > 1 {
		t.Fatalf("menu = %+v, pressed at %v", a.menu, at)
	}
	rectOf(t, tt, "Edit Rule")
	for _, text := range tt.Texts() {
		if strings.Contains(text, "Move") {
			t.Fatalf("the menu moves rules: %q", text)
		}
	}
	click(t, tt, "Disable Rule")
	if !a.ruleList()[1].Disabled {
		t.Fatal("the menu acted on another rule")
	}
	click(t, tt, ltr("shop.test"))
	if a.path != ruleDetailsPath || a.ruleReview.original != "shop" {
		t.Fatalf("a click opened %q on %s", a.ruleReview.original, a.path)
	}
}

// A rule being removed is off the list but still in the order.
func TestDraggingBesideARuleBeingRemoved(t *testing.T) {
	a, d, tt := orderedRules(t)
	held(a)
	a.removeRule("ports")
	a.refreshUI()
	tt.Advance(time.Second)
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if m := a.ruleOrder.pending; len(m) != 1 || m[0].ids[0] != "shop" || m[0].before != "bank" || len(d.moves) != 0 {
		t.Fatalf("pending = %+v", m)
	}
	if want := []string{"shop", "bank", "music", "iran"}; !reflect.DeepEqual(listed(t, a, tt), want) {
		t.Fatalf("rows = %q", listed(t, a, tt))
	}
}

// Moves of a rule that is then removed, or to a place before it, wait for the daemon while it
// goes. The others are still made, whichever of the two the daemon gets first and whichever
// answer comes first. If the rule stays, every move is made as the person made it.
func TestRemovingARuleThatMovesName(t *testing.T) {
	const (
		removed = "shop music iran ports"
		stays   = "shop music iran ports bank"
	)
	asMade := []string{"shop>bank", "bank>", "ports>bank"}
	for _, tc := range []struct {
		name    string
		steps   string // what the daemon does and what the app hears, in order; the rest follows
		refused error
		lost    bool
		order   string
		moves   []string
	}{
		{"after the move", "move remove answer", nil, false, removed, []string{"shop>bank", "bank>", "ports>"}},
		{"after every move", "move move move remove answer", nil, false, removed, asMade},
		{"before the move", "remove answer move", nil, false, removed, []string{"shop>bank", "shop>music", "ports>"}},
		{"before the move, answered after it", "remove move answer", nil, false, removed, []string{"shop>bank", "shop>music", "ports>"}},
		{"listed before the answer", "remove list move answer", nil, false, removed, []string{"shop>bank", "shop>music", "ports>"}},
		{"refused before the move", "remove answer move", errFake, false, stays, asMade},
		{"refused after the move", "move remove answer", errFake, false, stays, asMade},
		{"refused after every move", "remove move move move answer", errFake, false, stays, asMade},
		{"removed, but the answer is lost", "remove move answer", nil, true, "ports music iran shop", []string{"shop>bank", "shop>bank"}},
	} {
		for _, from := range []string{"list", "editor"} {
			t.Run(tc.name+", from the "+from, func(t *testing.T) {
				a, d, _ := orderedRules(t)
				d.failRemove, d.loseAnswer = tc.refused, tc.lost
				var calls []func()
				queue := func(fn func()) { calls = append(calls, fn) }
				next := func() {
					if len(calls) == 0 {
						t.Fatalf("nothing was sent after %q", d.moves)
					}
					fn := calls[0]
					calls = calls[1:]
					fn()
				}
				a.async = queue
				a.moveOrder(&a.ruleOrder, orderMove{[]string{"shop"}, "bank"}) // on its way
				a.moveOrder(&a.ruleOrder, orderMove{[]string{"bank"}, ""})
				a.moveOrder(&a.ruleOrder, orderMove{[]string{"ports"}, "bank"})
				var remove, answer func()
				a.async = func(fn func()) { remove = fn }
				if from == "list" {
					a.removeRule("bank")
				} else {
					a.rulePage.original = "bank"
					a.deleteSelectedRule()
				}
				// Lists are read when a step says so, and at the end.
				reload := a.ruleOrder.reload
				a.ruleOrder.reload = func() {}
				a.async = queue
				for _, step := range strings.Fields(tc.steps) {
					switch step {
					case "move":
						next()
					case "remove":
						post := a.post
						a.post = func(fn func()) { answer = fn }
						remove()
						a.post = post
					case "list":
						a.async = func(fn func()) { fn() }
						a.refreshLists()
						a.async = queue
					case "answer":
						if len(a.notices) != 0 {
							t.Fatalf("before the answer: %q", a.notices)
						}
						answer()
					}
				}
				for len(calls) > 0 {
					next()
				}
				a.async = func(fn func()) { fn() }
				reload()
				if !reflect.DeepEqual(d.moves, tc.moves) || shownRules(a) != tc.order || strings.Join(ruleTags(d.rules), " ") != tc.order {
					t.Fatalf("moves %q, shown %s, the daemon has %q", d.moves, shownRules(a), ruleTags(d.rules))
				}
				if a.ruleOrder.sending || len(a.ruleOrder.pending) != 0 {
					t.Fatalf("still to send: %+v", a.ruleOrder.pending)
				}
				var notices int
				if tc.lost {
					notices++ // the move couldn't be made either
				}
				if tc.refused != nil || tc.lost {
					if from == "list" {
						notices++
					} else if a.rulePage.err == "" {
						t.Fatal("the page doesn't say that the rule wasn't removed")
					}
				}
				if len(a.notices) != notices {
					t.Fatalf("notices %q", a.notices)
				}
			})
		}
	}
}

// Two rules next to each other may both go before the list is read again. A move to before
// the first goes to before the rule after both, whichever is gone first.
func TestRemovingTwoRulesAMoveIsNextTo(t *testing.T) {
	for _, order := range [][]string{{"bank", "music"}, {"music", "bank"}} {
		a, d, _ := orderedRules(t)
		release := held(a)
		for _, tag := range order {
			a.removeRule(tag)
		}
		a.moveOrder(&a.ruleOrder, orderMove{[]string{"shop"}, "bank"})
		release()
		if want := "ports shop iran"; shownRules(a) != want || strings.Join(ruleTags(d.rules), " ") != want || len(a.notices) != 0 {
			t.Fatalf("removing %q: shown %s, the daemon has %q, moves %q, notices %q", order, shownRules(a), ruleTags(d.rules), d.moves, a.notices)
		}
	}
}

func TestRefusedRuleMoveGoesBackAndReloads(t *testing.T) {
	a, d, tt := orderedRules(t)
	release := held(a)
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if shownRules(a) != "ports shop bank music iran" || len(d.moves) != 0 {
		t.Fatalf("before the daemon answered: %s, sent %q", shownRules(a), d.moves)
	}
	// Another client removed the rule it was to go before.
	d.refuse = status.Error(codes.NotFound, `move rules: "bank" to move before: not found`)
	d.rules = slices.Delete(slices.Clone(d.rules), 1, 2)
	release()
	tt.Advance(time.Second)
	if shownRules(a) != "ports music iran shop" || !reflect.DeepEqual(a.notices, []string{"Couldn't move the rule. The list has changed. Try again."}) {
		t.Fatalf("order = %s, notices %q", shownRules(a), a.notices)
	}
}

// An older daemon knows only positions, which the app doesn't trust with where traffic goes.
func TestOlderDaemonListsRulesWithoutMoves(t *testing.T) {
	a, d, tt := orderedRules(t)
	d.refuse = status.Error(codes.Unimplemented, "unknown method MoveRules")
	a.d = d.fakeDaemon // what it lists from now on
	send := a.ruleOrder.send
	a.ruleOrder.send = func(ctx context.Context, m orderMove) error {
		a.d = d
		defer func() { a.d = d.fakeDaemon }()
		return send(ctx, m)
	}
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if a.movableRules || len(d.moves) != 1 || len(a.notices) != 0 {
		t.Fatalf("movable %v, moves %q, notices %q", a.movableRules, d.moves, a.notices)
	}
	dragOnto(t, tt, ltr("shop.test"), ltr("bank.test"), false)
	if want := []string{"ports", "bank", "music", "iran", "shop"}; len(d.moves) != 1 || !reflect.DeepEqual(listed(t, a, tt), want) {
		t.Fatalf("moves %q, rows %q", d.moves, listed(t, a, tt))
	}
}

// A rule added, renamed or removed here shows before the list is fetched again. A move made
// meanwhile knows of it.
func TestRuleEditsKeepTheOrderOfAMove(t *testing.T) {
	o := orderedList{daemon: []string{"a", "b", "c"}, pending: []orderMove{{[]string{"c"}, "a"}}}
	o.edited("", "new")
	o.edited("", "new") // a refresh brought it first
	if got := strings.Join(o.order(), " "); got != "new c a b" {
		t.Fatalf("after adding a rule: %s", got)
	}
	o.edited("c", "sea")
	o.edited("a", "ay")
	if got := strings.Join(o.order(), " "); got != "new sea ay b" {
		t.Fatalf("after renaming the rule moved and its neighbour: %s", got)
	}
	o.forget("b")
	o.forget("gone")
	if got := strings.Join(o.order(), " "); got != "new sea ay" {
		t.Fatalf("after removing a rule: %s", got)
	}
}

// The list may come with a rule's new name before the answer to the save does.
func TestAMoveFollowsARuleRenamedByARefresh(t *testing.T) {
	a, d, _ := orderedRules(t)
	a.editRule(a.ruleByTag("bank"))
	a.rulePage.name = "savings"
	release := held(a)
	a.moveOrder(&a.ruleOrder, orderMove{[]string{"shop"}, "bank"})
	move := release
	release = held(a)
	a.saveRule()
	post := a.post
	var answer func()
	a.post = func(fn func()) { answer = fn }
	release()
	a.post, a.async = post, func(fn func()) { fn() }
	a.refreshLists()
	answer()
	move()
	if shownRules(a) != "ports shop savings music iran" || strings.Join(ruleTags(d.rules), " ") != shownRules(a) || len(a.notices) != 0 {
		t.Fatalf("rules %s, the daemon's %v, sent %q, notices %q", shownRules(a), ruleTags(d.rules), d.moves, a.notices)
	}
}

// Thousands of rules make the rows on screen and no more, their JSON is parsed once, and a
// drag parses and builds nothing.
func TestManyRulesStayCheap(t *testing.T) {
	const n = 3000
	a, d, tt := orderedRules(t, manyRules(n)...)
	if first, last := a.rulesList.Visible(); first != 0 || last > 20 {
		t.Fatalf("rows %d to %d are made", first, last)
	}
	if n := len(tt.Texts()); n > 200 {
		t.Fatalf("%d texts are made", n)
	}
	metas, list := reflect.ValueOf(a.rulesMetas).Pointer(), a.rulesList.list
	from, to := rectOf(t, tt, ltr("site4.test")).Center(), rectOf(t, tt, ltr("site0.test"))
	drop := ui.Point{X: from.X, Y: to.Y + 2}
	tt.Press(from, 0)
	for i := range 20 {
		tt.MoveTo(ui.Point{X: from.X, Y: from.Y - float32(i)})
		tt.Frame()
	}
	tt.MoveTo(drop)
	if a.rulesList.list != list {
		t.Fatal("the drag built the list anew")
	}
	tt.Release(drop)
	tt.Advance(time.Second)
	if !reflect.DeepEqual(d.moves, []string{"r4>r0"}) || a.rules.rules[0].RuleTag != "r4" || len(a.rules.rules) != n {
		t.Fatalf("moves = %q", d.moves)
	}
	if reflect.ValueOf(a.rulesMetas).Pointer() != metas {
		t.Fatal("the move parsed the rules again")
	}
}

// A drop far down the list doesn't send the list back to its top.
func TestAMoveKeepsTheScroll(t *testing.T) {
	a, d, tt := orderedRules(t, manyRules(200)...)
	a.rulesList.ScrollTo(100, s.Start)
	tt.Advance(time.Second)
	first, _ := a.rulesList.Visible()
	title := func(i int) string { return ltr(a.metaFor(a.rules.rules[i]).info.title) }
	dragOnto(t, tt, title(first+4), title(first+2), false)
	if len(d.moves) != 1 {
		t.Fatalf("moves = %q", d.moves)
	}
	if now, _ := a.rulesList.Visible(); now < first-1 || now > first+1 {
		t.Fatalf("the list went from row %d to %d", first, now)
	}
}

// Settings saved when the rules were in sections that fold still load.
func TestOldFoldedRuleSectionsAreIgnored(t *testing.T) {
	a := newTestApp(ukServers())
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	old := `{"collapsed_subscriptions":["s1"],"collapsed_rule_sections":["Applications","Domains"],"rule_scroll_key":"h:Domains","rule_scroll_row":2,"favourite_servers":["s1/c2"]}`
	if err := os.WriteFile(a.guiSettingsFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	a.loadGUISettings()
	if !a.collapsedSubs["s1"] || len(a.favourites) != 1 {
		t.Fatalf("the rest of the settings: %v %v", a.collapsedSubs, a.favourites)
	}
	tt := tester(a)
	click(t, tt, "RULES")
	for _, title := range []string{"google +1", "bank.test", "Spotify"} {
		rectOf(t, tt, ltr(title))
	}
	a.flushGUISettings()
	if saved, _ := os.ReadFile(a.guiSettingsFile); strings.Contains(string(saved), "collapsed_rule_sections") {
		t.Fatalf("saved again: %s", saved)
	}
}

// What no rule matched is no rule of the list: it can't be dragged, and a rule dropped below it
// is the last one.
func TestEverythingElseStaysLast(t *testing.T) {
	a, d, tt := orderedRules(t)
	dragOnto(t, tt, "Everything else", ltr("bank.test"), false)
	if len(d.moves) != 0 || shownRules(a) != "ports bank music iran shop" {
		t.Fatalf("dragging everything else: moves %q, order %s", d.moves, shownRules(a))
	}
	dragOnto(t, tt, ltr("bank.test"), "Everything else", true)
	if want := []string{"bank>"}; !reflect.DeepEqual(d.moves, want) || shownRules(a) != "ports music iran shop bank" {
		t.Fatalf("a rule dropped below it: moves %q, order %s", d.moves, shownRules(a))
	}
	rest, _ := tt.Find("Everything else")
	if last, ok := tt.Find(ltr("bank.test")); !ok || rest.Y < last.Y+last.H {
		t.Fatalf("everything else is at %v, the last rule at %v", rest, last)
	}
}
