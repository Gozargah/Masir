package subs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/order"
)

// orderedManager has subscriptions named by names, added in that order a minute apart, and
// returns their IDs by name.
func orderedManager(t *testing.T, names ...string) (*Manager, *provider, map[string]string) {
	t.Helper()
	p := newProvider(t, links())
	m := newTestManager(t, nil)
	now := time.Now()
	m.now = func() time.Time { now = now.Add(time.Minute); return now }
	ids := map[string]string{}
	for _, name := range names {
		ids[name] = addNamed(t, m, p, name)
	}
	return m, p, ids
}

func addNamed(t *testing.T, m *Manager, p *provider, name string) string {
	t.Helper()
	s, err := m.Add(context.Background(), p.srv.URL+"/"+name, name, 0)
	if err != nil {
		t.Fatal(err)
	}
	return s.ID
}

func wantOrder(t *testing.T, m *Manager, want string) {
	t.Helper()
	all, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range all {
		got = append(got, s.Name)
	}
	if strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func mustMove(t *testing.T, m *Manager, before string, ids ...string) {
	t.Helper()
	if moved, err := m.Move(ids, before); err != nil || !moved {
		t.Fatalf("move = %v, %v", moved, err)
	}
}

func TestOrderSurvivesEverythingElse(t *testing.T) {
	ctx := context.Background()
	m, p, ids := orderedManager(t, "a", "b", "c")
	wantOrder(t, m, "a b c")
	mustMove(t, m, ids["a"], ids["c"])
	wantOrder(t, m, "c a b")

	if _, err := m.Update(ctx, ids["a"]); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "c a b")

	ids["d"] = addNamed(t, m, p, "d")
	wantOrder(t, m, "c a b d")
	if err := m.Remove(ctx, ids["a"]); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "c b d")
	raw, err := os.ReadFile(m.orderPath())
	if err != nil || strings.Contains(string(raw), ids["a"]) {
		t.Fatalf("the removed subscription is still in the order: %s, %v", raw, err)
	}

	// A new manager on the same directory is what a restarted daemon has.
	again, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, again, "c b d")
	mustMove(t, again, "", ids["c"], ids["b"])
	wantOrder(t, again, "d c b")
}

func TestRefusedMoveChangesNothing(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b", "c")
	mustMove(t, m, ids["a"], ids["c"])
	before, err := os.ReadFile(m.orderPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(context.Background(), ids["b"]); err != nil {
		t.Fatal(err)
	}
	afterRemove, _ := os.ReadFile(m.orderPath())
	if string(before) == string(afterRemove) {
		t.Fatal("removing didn't drop the subscription from the order")
	}
	for name, tc := range map[string]struct {
		ids    []string
		before string
		want   error
	}{
		"next to one removed meanwhile": {[]string{ids["a"]}, ids["b"], order.ErrNotFound},
		"one removed meanwhile":         {[]string{ids["a"], ids["b"]}, "", order.ErrNotFound},
		"a file that isn't one":         {[]string{"order"}, "", order.ErrNotFound},
		"nothing":                       {nil, ids["a"], order.ErrInvalid},
		"before itself":                 {[]string{ids["a"]}, ids["a"], order.ErrInvalid},
	} {
		if moved, err := m.Move(tc.ids, tc.before); moved || !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, %v; want %v", name, moved, err, tc.want)
		}
	}
	if now, _ := os.ReadFile(m.orderPath()); string(now) != string(afterRemove) {
		t.Fatalf("a refused move wrote %s", now)
	}
	wantOrder(t, m, "c a")
}

func TestMoveToTheSamePlaceWritesNothing(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b")
	if err := os.Remove(m.orderPath()); err != nil { // the places saved as they were added
		t.Fatal(err)
	}
	if moved, err := m.Move([]string{ids["a"]}, ids["b"]); moved || err != nil {
		t.Fatalf("move = %v, %v", moved, err)
	}
	if _, err := os.Stat(m.orderPath()); !os.IsNotExist(err) {
		t.Fatalf("an order was saved for nothing: %v", err)
	}
}

// A subscription's age, which places it until something is moved, is in its own file. Its
// place is saved when it is added, so a file that can't be read for a while, and a move made
// meanwhile, don't send it to the end.
func TestUnreadableSubscriptionKeepsItsPlaceBeforeAnyMove(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b", "c")
	saved, err := m.readOrder()
	if want := []string{ids["a"], ids["b"], ids["c"]}; err != nil || !slices.Equal(saved.Subscriptions, want) {
		t.Fatalf("saved order = %v, %v; want %v", saved.Subscriptions, err, want)
	}
	breakAndMove(t, m, ids)
}

// breakAndMove makes b unreadable, moves c first, repairs b and wants it after a still.
func breakAndMove(t *testing.T, m *Manager, ids map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(m.path(ids["b"]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.path(ids["b"]), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "a c")
	mustMove(t, m, ids["a"], ids["c"])
	wantOrder(t, m, "c a")
	if err := os.WriteFile(m.path(ids["b"]), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "c a b")
}

// Subscriptions added by a daemon that saved no place until the first move get theirs at
// the start.
func TestSubscriptionsFromBeforeGetTheirPlacesAtTheStart(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b", "c")
	if err := os.Remove(m.orderPath()); err != nil {
		t.Fatal(err)
	}
	m = restarted(t, m)
	if _, err := os.Stat(m.orderPath()); !os.IsNotExist(err) {
		t.Fatalf("the order was saved before the daemon could log a failure: %v", err)
	}
	m.KeepOrder()
	saved, err := m.readOrder()
	if want := []string{ids["a"], ids["b"], ids["c"]}; err != nil || !slices.Equal(saved.Subscriptions, want) {
		t.Fatalf("saved order = %v, %v; want %v", saved.Subscriptions, err, want)
	}
	breakAndMove(t, m, ids)
}

// A new subscription and a start keep what is saved: an order the person made, the order of
// a subscription's servers, and a file that isn't an order, which is theirs to repair until
// a move replaces it.
func TestKeepingPlacesLeavesTheSavedOrderAlone(t *testing.T) {
	m, p, ids := orderedManager(t, "a", "b")
	mustMove(t, m, ids["a"], ids["b"])
	saved, err := m.readOrder()
	if err != nil {
		t.Fatal(err)
	}
	saved.Servers = map[string][]string{ids["a"]: {"x", "y"}}
	if err := m.writeOrder(saved); err != nil {
		t.Fatal(err)
	}
	ids["c"] = addNamed(t, m, p, "c")
	m = restarted(t, m)
	m.KeepOrder()
	wantOrder(t, m, "b a c")
	saved, err = m.readOrder()
	if want := []string{ids["b"], ids["a"], ids["c"]}; err != nil || !slices.Equal(saved.Subscriptions, want) || !slices.Equal(saved.Servers[ids["a"]], []string{"x", "y"}) {
		t.Fatalf("saved = %+v, %v; want %v and the servers of a", saved, err, want)
	}

	if err := os.WriteFile(m.orderPath(), []byte("{not an order"), 0o600); err != nil {
		t.Fatal(err)
	}
	addNamed(t, m, p, "d")
	restarted(t, m).KeepOrder()
	if raw, _ := os.ReadFile(m.orderPath()); string(raw) != "{not an order" {
		t.Fatalf("a file that isn't an order was replaced without a move: %s", raw)
	}
}

func TestMyServersMovesAndStartsLastWhenRefilled(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b")
	fill := func() Config {
		t.Helper()
		configs, _, err := ParseLocal(context.Background(), []byte(links()))
		if err != nil {
			t.Fatal(err)
		}
		added, err := m.AddLocal(configs[:1])
		if err != nil {
			t.Fatal(err)
		}
		return added[0]
	}
	own := fill()
	wantOrder(t, m, "a b My Servers")
	mustMove(t, m, ids["a"], LocalID)
	wantOrder(t, m, "My Servers a b")
	if _, err := m.RemoveLocal(context.Background(), own.ID); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "a b")
	fill()
	wantOrder(t, m, "a b My Servers")
}

// A hand-edited order may name a subscription twice, and one that is removed goes entirely.
func TestRemovedSubscriptionLeavesARepeatedOrder(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b")
	content := fmt.Sprintf(`{"subscriptions":[%q,%q,%q,%q]}`, LocalID, ids["a"], LocalID, ids["b"])
	if err := os.WriteFile(m.orderPath(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	m.forgetOrder(LocalID)
	saved, err := m.readOrder()
	if want := []string{ids["a"], ids["b"]}; err != nil || !slices.Equal(saved.Subscriptions, want) {
		t.Fatalf("saved order = %v, %v; want %v", saved.Subscriptions, err, want)
	}
}

func TestUnreadableSubscriptionKeepsItsPlace(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b", "c")
	mustMove(t, m, "", ids["a"])
	wantOrder(t, m, "b c a")
	raw, err := os.ReadFile(m.path(ids["c"]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.path(ids["c"]), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "b a")
	mustMove(t, m, ids["b"], ids["a"])
	if err := os.WriteFile(m.path(ids["c"]), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, m, "a b c")
}

func TestBrokenOrderFileListsByAge(t *testing.T) {
	m, _, ids := orderedManager(t, "a", "b")
	for i, content := range []string{"{", `["` + ids["b"] + `"]`, `{"subscriptions":null}`} {
		if err := os.WriteFile(filepath.Join(m.dir, "order.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		wantOrder(t, m, "a b")
		if i == 0 {
			mustMove(t, m, ids["a"], ids["b"])
			wantOrder(t, m, "b a")
		}
	}
	// Repeated and unknown names, as after a hand edit, are taken for what they are.
	content := fmt.Sprintf(`{"subscriptions":["gone",%q,%q,%q]}`, ids["b"], ids["a"], ids["b"])
	if err := os.WriteFile(m.orderPath(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	all, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{all[0].ID, all[1].ID}
	saved, _ := m.readOrder()
	if got := movable(all, saved.Subscriptions, nil); !slices.Equal(got, listed) {
		t.Fatalf("a move would start from %v, but the list shows %v", got, listed)
	}
}

// What goes wrong when places are saved at the start is in the daemon's log.
func TestKeepOrderLogsWhatItCantDo(t *testing.T) {
	m, _, _ := orderedManager(t, "a", "b")
	if err := os.Remove(m.orderPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.orderPath(), 0o700); err != nil { // a folder where the file goes
		t.Fatal(err)
	}
	var logged []string
	m.Log = func(level, msg string) { logged = append(logged, level+": "+msg) }
	m.KeepOrder()
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "warn: ") || !strings.Contains(logged[0], "subscriptions' order") {
		t.Fatalf("logged %q, want one warning about the subscriptions' order", logged)
	}
	wantOrder(t, m, "a b")
}
