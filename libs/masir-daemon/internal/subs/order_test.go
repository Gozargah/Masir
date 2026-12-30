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
	if moved, err := m.Move([]string{ids["a"]}, ids["b"]); moved || err != nil {
		t.Fatalf("move = %v, %v", moved, err)
	}
	if _, err := os.Stat(m.orderPath()); !os.IsNotExist(err) {
		t.Fatalf("an order was saved for nothing: %v", err)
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
