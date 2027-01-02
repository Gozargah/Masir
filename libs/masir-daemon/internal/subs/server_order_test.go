package subs

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/order"
)

// serverList is a provider's document with a server for each word: "name", or "name@host"
// when the host isn't the name's.
func serverList(words string) string {
	var out []string
	for _, w := range strings.Fields(words) {
		name, host, ok := strings.Cut(w, "@")
		if !ok {
			host = strings.ToLower(name)
		}
		out = append(out, outboundJSON(name, host+".example.com", ""))
	}
	return "[" + strings.Join(out, ",") + "]"
}

// reorderable is a subscription with the servers in words, and their IDs by name.
func reorderable(t *testing.T, words string) (*Manager, *provider, string, map[string]string) {
	t.Helper()
	p := newProvider(t, serverList(words))
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), p.srv.URL, "Provider", 0)
	if err != nil {
		t.Fatal(err)
	}
	return m, p, s.ID, idsByName(s)
}

func idsByName(s *Subscription) map[string]string {
	ids := map[string]string{}
	for _, c := range s.Configs {
		ids[c.Name] = c.ID
	}
	return ids
}

func serverNames(s *Subscription) string {
	var names []string
	for _, c := range s.Configs {
		names = append(names, c.Name)
	}
	return strings.Join(names, " ")
}

// wantServers checks the order every way of reading a subscription gives.
func wantServers(t *testing.T, m *Manager, id, want string, reordered bool) *Subscription {
	t.Helper()
	got, err := m.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	all, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(s Subscription) bool { return s.ID == id })
	if i < 0 {
		t.Fatal("the subscription isn't listed")
	}
	for _, s := range []*Subscription{got, &all[i]} {
		if serverNames(s) != want || s.Reordered != reordered {
			t.Fatalf("servers = %s, reordered %v; want %s, %v", serverNames(s), s.Reordered, want, reordered)
		}
	}
	return got
}

func mustMoveServers(t *testing.T, m *Manager, sub, before string, ids ...string) {
	t.Helper()
	if moved, err := m.MoveConfigs(sub, ids, before); err != nil || !moved {
		t.Fatalf("move = %v, %v", moved, err)
	}
}

func refresh(t *testing.T, m *Manager, p *provider, id, words string) *Subscription {
	t.Helper()
	p.set(serverList(words), http.StatusOK)
	s, err := m.Update(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// restarted is the manager a restarted daemon has.
func restarted(t *testing.T, m *Manager) *Manager {
	t.Helper()
	again, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	return again
}

func TestFollowProvider(t *testing.T) {
	for _, tc := range []struct{ name, saved, provider, want string }{
		{"nothing new", "c a b", "a b c", "c a b"},
		{"the provider reorders", "c a b", "b a c", "c a b"},
		{"one is gone", "c a b", "b c", "c b"},
		{"new after one that moved", "c a b", "a b c n", "c n a b"},
		{"new after one that stayed", "c a b", "a n b c", "c a n b"},
		{"new and first", "c a b", "n a b c", "n c a b"},
		{"several new in a row", "c a b", "a n1 n2 n3 b c", "c a n1 n2 n3 b"},
		{"several new and first", "c a b", "n1 n2 a b c", "n1 n2 c a b"},
		{"new in several places", "c a b", "n1 a n2 b n3 n4 c n5", "n1 c n5 a n2 b n3 n4"},
		{"new in place of one that is gone", "c a b", "a n c", "c a n"},
		{"new after one that is gone", "c b a", "a n c", "c a n"},
		{"none is left", "c a b", "x y", ""},
		{"nothing was moved", "", "a b", ""},
		{"names repeated by hand", "c a c b a", "a b c", "c a b"},
		{"servers with one ID", "b a", "a n n b", "b a n"},
	} {
		got := followProvider(strings.Fields(tc.saved), strings.Fields(tc.provider))
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
}

// Every read arranges the servers, and few subscriptions have an order of their own.
func TestArrangingWithoutAnOrderCostsNothing(t *testing.T) {
	configs := make([]Config, 1000)
	for i := range configs {
		configs[i].ID = strconv.Itoa(i)
	}
	saved := savedOrder{Servers: map[string][]string{"other": {"2", "1"}, LocalID: {"2", "1"}}}
	for _, id := range []string{"provider", LocalID} {
		s := &Subscription{ID: id, Configs: configs}
		if n := testing.AllocsPerRun(10, func() { saved.arrange(s) }); n != 0 || s.Reordered || s.Configs[1].ID != "1" {
			t.Errorf("%s: %v allocations, reordered %v", id, n, s.Reordered)
		}
	}
}

func TestProviderServersKeepTheUsersOrder(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C D")
	wantServers(t, m, sub, "A B C D", false)
	// Until something moves, the provider's order is followed and nothing is saved.
	refresh(t, m, p, sub, "B A C D")
	wantServers(t, m, sub, "B A C D", false)
	if saved, err := m.readOrder(); err != nil || len(saved.Servers) != 0 {
		t.Fatalf("an order of servers was saved for nothing: %v, %v", saved.Servers, err)
	}

	mustMoveServers(t, m, sub, ids["B"], ids["D"], ids["C"])
	moved := wantServers(t, m, sub, "D C B A", true)
	for name, id := range idsByName(moved) {
		if ids[name] != id {
			t.Fatalf("the move changed the ID of %s", name)
		}
	}
	if raw, _ := os.ReadFile(m.path(sub)); strings.Contains(string(raw), "eordered") {
		t.Fatal("what is worked out for the list was saved")
	}

	// The provider adds, drops and renames servers, and reorders the rest.
	refreshed := refresh(t, m, p, sub, "A N1 N2 Renamed@c D N3")
	const want = "D N3 Renamed A N1 N2"
	if serverNames(refreshed) != want || !refreshed.Reordered {
		t.Fatalf("the refresh returned %s", serverNames(refreshed))
	}
	got := idsByName(wantServers(t, m, sub, want, true))
	if got["Renamed"] != ids["C"] || got["D"] != ids["D"] || got["A"] != ids["A"] {
		t.Fatal("a server that stayed has another ID")
	}
	// The new ones have their places now, whatever the provider does with them.
	refresh(t, m, p, sub, "N3 N2 N1 D Renamed@c A")
	wantServers(t, m, sub, want, true)

	again := restarted(t, m)
	wantServers(t, again, sub, want, true)
	if _, err := again.Add(context.Background(), newProvider(t, serverList("X Y")).srv.URL, "Other", 0); err != nil {
		t.Fatal(err)
	}
	wantServers(t, again, sub, want, true)
	// The two orders share a file, and neither move loses the other.
	mustMove(t, again, "", sub)
	wantServers(t, again, sub, want, true)
	mustMoveServers(t, again, sub, "", got["D"])
	wantOrder(t, again, "Other Provider")
	if err := again.Remove(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(m.orderPath()); strings.Contains(string(raw), sub) {
		t.Fatalf("the removed subscription is still in the order: %s", raw)
	}
}

// A provider that changes a server's settings gives it a new content hash. While it can be
// told which server it was, by its name or its address, it keeps its ID and so its place. One
// that shares neither is a new server.
func TestRotatedServersKeepTheirPlaces(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C")
	mustMoveServers(t, m, sub, ids["A"], ids["C"])
	wantServers(t, m, sub, "C A B", true)

	p.set("["+outboundJSON("A", "a.example.com", "")+","+outboundJSON("B", "b2.example.com", "")+","+outboundJSON("C", "c2.example.com", "")+"]", http.StatusOK)
	if _, err := m.Update(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	if got := idsByName(wantServers(t, m, sub, "C A B", true)); got["C"] != ids["C"] || got["B"] != ids["B"] {
		t.Fatal("a rotated server lost its ID")
	}

	// C is another server under another name: it goes where the provider has it, after B.
	refresh(t, m, p, sub, "A B@b2 Z")
	wantServers(t, m, sub, "A B Z", true)
}

// Servers that share a name are told apart by which comes first at the provider. A move
// must not change that, or a refresh and a pinned rule would take one for the other.
func TestNamesakesAreToldApartByTheProvidersOrder(t *testing.T) {
	m, p, sub, _ := reorderable(t, "Pool@one Pool@two A")
	s, _ := m.Get(sub)
	one, two := s.Configs[0], s.Configs[1]
	mustMoveServers(t, m, sub, one.ID, two.ID)
	if c, ok := m.Find(sub, "gone", "Pool"); !ok || c.ID != one.ID {
		t.Fatalf("the name leads to %s after the move, %s before it", c.ID, one.ID)
	}
	refresh(t, m, p, sub, "Pool@one-new Pool@two-new A")
	s = wantServers(t, m, sub, "Pool Pool A", true)
	if s.Configs[0].ID != two.ID || s.Configs[0].Address != "two-new.example.com" || s.Configs[1].ID != one.ID || s.Configs[1].Address != "one-new.example.com" {
		t.Fatalf("the servers were mixed up: %s at %s, %s at %s", s.Configs[0].ID, s.Configs[0].Address, s.Configs[1].ID, s.Configs[1].Address)
	}
}

func TestResetToTheProvidersOrder(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C")
	if reset, err := m.ResetConfigs(sub); reset || err != nil {
		t.Fatalf("a reset with nothing to reset = %v, %v", reset, err)
	}
	mustMoveServers(t, m, sub, ids["A"], ids["C"])
	refresh(t, m, p, sub, "B A N C")
	wantServers(t, m, sub, "C A N B", true)
	if reset, err := m.ResetConfigs(sub); !reset || err != nil {
		t.Fatalf("reset = %v, %v", reset, err)
	}
	wantServers(t, m, sub, "B A N C", false)
	m = restarted(t, m)
	wantServers(t, m, sub, "B A N C", false)
	refresh(t, m, p, sub, "C B A")
	wantServers(t, m, sub, "C B A", false)

	// Moved back by hand, there is nothing to reset either, and the provider is followed.
	mustMoveServers(t, m, sub, "", ids["C"])
	wantServers(t, m, sub, "B A C", true)
	mustMoveServers(t, m, sub, ids["B"], ids["C"])
	wantServers(t, m, sub, "C B A", false)

	if _, err := m.ResetConfigs("0123456789abcdef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such subscription: %v", err)
	}
	if _, err := m.ResetConfigs(LocalID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no servers of one's own: %v", err)
	}
}

func TestRefusedServerMoveChangesNothing(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C D")
	mustMoveServers(t, m, sub, ids["A"], ids["D"])
	refresh(t, m, p, sub, "A C D") // B is removed meanwhile
	before, err := os.ReadFile(m.orderPath())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		sub    string
		ids    []string
		before string
		want   error
	}{
		"next to one removed meanwhile": {sub, []string{ids["A"]}, ids["B"], order.ErrNotFound},
		"one removed meanwhile":         {sub, []string{ids["A"], ids["B"]}, "", order.ErrNotFound},
		"nothing":                       {sub, nil, ids["A"], order.ErrInvalid},
		"twice":                         {sub, []string{ids["A"], ids["A"]}, "", order.ErrInvalid},
		"before itself":                 {sub, []string{ids["A"]}, ids["A"], order.ErrInvalid},
		"no such subscription":          {"0123456789abcdef", []string{ids["A"]}, "", ErrNotFound},
		"a path":                        {"../active", []string{ids["A"]}, "", ErrNotFound},
	} {
		if moved, err := m.MoveConfigs(tc.sub, tc.ids, tc.before); moved || !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, %v; want %v", name, moved, err, tc.want)
		}
	}
	if moved, err := m.MoveConfigs(sub, []string{ids["D"]}, ids["A"]); moved || err != nil {
		t.Errorf("a move to the same place = %v, %v", moved, err)
	}
	if now, _ := os.ReadFile(m.orderPath()); string(now) != string(before) {
		t.Fatalf("a refused move wrote %s", now)
	}
	wantServers(t, m, sub, "D A C", true)
}

// A subscription given another address keeps what it can of the order, and none when
// nothing of it is left.
func TestAnotherAddressKeepsTheServersThatStay(t *testing.T) {
	m, _, sub, ids := reorderable(t, "A B C")
	mustMoveServers(t, m, sub, ids["A"], ids["C"])
	for _, tc := range []struct {
		words, want string
		reordered   bool
	}{{"A N C", "C A N", true}, {"X Y", "X Y", false}} {
		url := newProvider(t, serverList(tc.words)).srv.URL
		s, err := m.Alter(context.Background(), sub, nil, &url, nil)
		if err != nil || serverNames(s) != tc.want {
			t.Fatalf("alter = %s, %v; want %s", serverNames(s), err, tc.want)
		}
		wantServers(t, m, sub, tc.want, tc.reordered)
	}
}

// An older daemon refreshes a subscription and knows nothing of the order. What it left is
// put in order all the same, and settled by the next refresh.
func TestOrderOutlivesAnOlderDaemon(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C")
	mustMoveServers(t, m, sub, ids["A"], ids["C"])
	saved, err := os.ReadFile(m.orderPath())
	if err != nil {
		t.Fatal(err)
	}
	refresh(t, m, p, sub, "A N C")
	if err := os.WriteFile(m.orderPath(), saved, 0o600); err != nil {
		t.Fatal(err)
	}
	wantServers(t, m, sub, "C A N", true)
	refresh(t, m, p, sub, "N A C")
	wantServers(t, m, sub, "N C A", true)
}

func TestMyServersAreReorderedThemselves(t *testing.T) {
	ctx := context.Background()
	m := newTestManager(t, nil)
	add := func(words string) []Config {
		t.Helper()
		configs, _, err := ParseLocal(ctx, []byte(serverList(words)))
		if err != nil {
			t.Fatal(err)
		}
		added, err := m.AddLocal(configs)
		if err != nil {
			t.Fatal(err)
		}
		return added
	}
	own := add("A B C")
	before, _ := m.Get(LocalID)
	mustMoveServers(t, m, LocalID, own[0].ID, own[2].ID)
	s := wantServers(t, m, LocalID, "C A B", false)
	if !s.UpdatedAt.Equal(before.UpdatedAt) || s.Configs[0].ID != own[2].ID || string(s.Configs[0].SourceJSON) != string(own[2].SourceJSON) {
		t.Fatal("the move changed more than the order")
	}
	if saved, err := m.readOrder(); err != nil || len(saved.Servers) != 0 {
		t.Fatalf("the order of My Servers was saved beside it: %v, %v", saved.Servers, err)
	}
	m = restarted(t, m)
	wantServers(t, m, LocalID, "C A B", false)

	// New ones still go first, and changing or removing one leaves the others.
	add("D")
	wantServers(t, m, LocalID, "D C A B", false)
	name := "Renamed"
	prev, next, err := m.Edit(LocalID, own[0].ID, &name, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Replace(LocalID, prev, next); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveConfig(ctx, LocalID, own[2].ID); err != nil {
		t.Fatal(err)
	}
	wantServers(t, m, LocalID, "D Renamed B", false)
	if moved, err := m.MoveConfigs(LocalID, []string{own[1].ID}, own[2].ID); moved || !errors.Is(err, order.ErrNotFound) {
		t.Fatalf("next to the one removed: %v, %v", moved, err)
	}
	if _, err := m.ResetConfigs(LocalID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reset = %v", err)
	}
	wantServers(t, m, LocalID, "D Renamed B", false)
}
