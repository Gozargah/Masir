package subs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// edit saves doc as the person's version of a server, as the daemon does.
func edit(t *testing.T, m *Manager, sub, id, doc string) Config {
	t.Helper()
	prev, next, err := m.Edit(sub, id, nil, []byte(doc), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Replace(sub, prev, next); err != nil {
		t.Fatal(err)
	}
	return server(t, m, sub, id)
}

func server(t *testing.T, m *Manager, sub, id string) Config {
	t.Helper()
	c, err := m.Config(sub, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// document is the JSON a client gets to edit.
func document(t *testing.T, c Config) string {
	t.Helper()
	doc, err := c.Document()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := json.Compact(&out, doc); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// listing names the servers of s with the hosts that aren't their names', the person's versions
// with a star: "A*@mine A B".
func listing(s *Subscription) string {
	var out []string
	for _, c := range s.Configs {
		name := c.Name
		if c.Edited() {
			name += "*"
		}
		if host := strings.TrimSuffix(c.Address, ".example.com"); host != strings.ToLower(c.Name) {
			name += "@" + host
		}
		out = append(out, name)
	}
	return strings.Join(out, " ")
}

func wantListing(t *testing.T, m *Manager, sub, want string) *Subscription {
	t.Helper()
	s, err := m.Get(sub)
	if err != nil {
		t.Fatal(err)
	}
	if got := listing(s); got != want {
		t.Fatalf("servers = %s, want %s", got, want)
	}
	ids := map[string]bool{}
	for _, c := range s.Configs {
		if ids[c.ID] {
			t.Fatalf("two servers have the id %s: %s", c.ID, listing(s))
		}
		ids[c.ID] = true
	}
	return s
}

func TestAnEditIsKeptBesideTheProvidersServer(t *testing.T) {
	for _, tc := range []struct {
		name, edit, refreshed, want string
	}{
		{"nothing changed", "B@mine", "A B C", "A B*@mine B C"},
		{"other servers changed", "B@mine", "N A@new B C", "N A@new B*@mine B C"},
		{"the provider changed it", "B@mine", "A B@new C", "A B*@mine B@new C"},
		{"the provider renamed it", "B@mine", "A Bee@b C", "A B*@mine Bee@b C"},
		{"renamed here, changed there", "Home@mine", "A B@new C", "A Home*@mine B@new C"},
		{"renamed here only", "Home@b", "A B C", "A Home*@b B C"},
		{"the provider has what was edited in", "B@mine", "A B@mine C", "A B*@mine B@mine C"},
		{"the provider moved it", "B@mine", "C A B", "C A B*@mine B"},
		{"the provider dropped it", "B@mine", "A C", "A B*@mine C"},
		{"the provider dropped it and the one before", "B@mine", "C", "B*@mine C"},
		{"another server has the name now", "C@mine", "A C", "A C*@mine C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, p, sub, ids := reorderable(t, "A B C")
			id, host, _ := strings.Cut(tc.edit, "@")
			of := "B"
			if id == "C" {
				of = "C"
			}
			mine := edit(t, m, sub, ids[of], outboundJSON(id, host+".example.com", ""))
			if mine.ID != ids[of] || !mine.Edited() || server(t, m, sub, mine.EditedFrom).Name != of {
				t.Fatalf("edited = %+v", mine)
			}
			for range 2 { // a second refresh finds what the first one left
				s := refresh(t, m, p, sub, tc.refreshed)
				if got := listing(s); got != tc.want {
					t.Fatalf("after a refresh = %s, want %s", got, tc.want)
				}
				m = restarted(t, m)
				wantListing(t, m, sub, tc.want)
				if now := server(t, m, sub, mine.ID); document(t, now) != document(t, mine) || now.EditedFrom != mine.EditedFrom {
					t.Fatalf("the edit = %+v, was %+v", now, mine)
				}
			}
		})
	}
}

// A provider can drop a server for a while. Its version is then the same one again.
func TestTheProvidersVersionComesBack(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B C")
	edit(t, m, sub, ids["B"], outboundJSON("B", "mine.example.com", ""))
	refresh(t, m, p, sub, "A C")
	refresh(t, m, p, sub, "C B A")
	wantListing(t, m, sub, "C B*@mine B A")
	if _, err := m.RemoveConfig(context.Background(), sub, ids["B"]); err != nil {
		t.Fatal(err)
	}
	if s := wantListing(t, m, sub, "C B A"); idsByName(s)["B"] != ids["B"] {
		t.Fatal("the provider's version didn't get the id back")
	}
}

func TestAnEditOfAnEditMakesNoCopy(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B")
	first := edit(t, m, sub, ids["A"], outboundJSON("A", "mine.example.com", ""))
	second := edit(t, m, sub, ids["A"], outboundJSON("Home", "other.example.com", ""))
	if second.EditedFrom != first.EditedFrom {
		t.Fatalf("first %+v, then %+v", first, second)
	}
	wantListing(t, m, sub, "Home*@other A B")

	// The provider's version is a server like any other, and can be edited too.
	edit(t, m, sub, first.EditedFrom, outboundJSON("A", "third.example.com", ""))
	wantListing(t, m, sub, "Home*@other A*@third A B")
	refresh(t, m, p, sub, "B A@new")
	wantListing(t, m, sub, "B Home*@other A*@third A@new")
	if _, err := m.RemoveConfig(context.Background(), sub, first.EditedFrom); err != nil {
		t.Fatal(err)
	}
	wantListing(t, m, sub, "B Home*@other A@new")
	refresh(t, m, p, sub, "A@new B")
	wantListing(t, m, sub, "Home*@other A@new B")
}

func TestTheIdentityGoesWithTheEdit(t *testing.T) {
	ctx := context.Background()
	m, p, sub, ids := reorderable(t, "A B C")
	id := ids["A"]
	mustMoveServers(t, m, sub, "", id)
	if err := m.SetActive(server(t, m, sub, id).Active(sub)); err != nil {
		t.Fatal(err)
	}
	tested := Latency{Ms: 42, TestedAt: time.Now()}
	if kept, err := m.saveLatencies(sub, []latencyResult{{id, tested}}, map[string]string{id: server(t, m, sub, id).ContentID()}); err != nil || len(kept) != 1 {
		t.Fatalf("latency: %v, %v", kept, err)
	}
	check := func(want, name, host string) {
		t.Helper()
		if s := wantListing(t, m, sub, want); !s.Reordered {
			t.Fatal("the person's order is lost")
		}
		if c := server(t, m, sub, id); c.Edited() && (c.Latency == nil || c.Latency.Ms != 42) {
			t.Fatalf("server = %+v", c)
		}
		if a, err := m.Active(); err != nil || a.ConfigID != id || a.Name != name || !strings.Contains(string(a.Outbound), host+".example.com") {
			t.Fatalf("selection = %+v, %v", a, err)
		}
		if c, ok := m.Find(sub, id, "A"); !ok || c.ID != id || c.Name != name {
			t.Fatalf("pinned = %+v, %v", c, ok)
		}
	}
	edit(t, m, sub, id, outboundJSON("Home", "mine.example.com", ""))
	check("B C Home*@mine A", "Home", "mine")
	refresh(t, m, p, sub, "A N B C")
	check("B C Home*@mine A N", "Home", "mine")
	refresh(t, m, p, sub, "N B C")
	check("B C Home*@mine N", "Home", "mine")
	refresh(t, m, p, sub, "A N B C")
	check("B C Home*@mine A N", "Home", "mine")
	mustMoveServers(t, m, sub, ids["B"], id)
	check("Home*@mine B C A N", "Home", "mine")

	// Without the edit, all of it is the provider's server's again.
	if _, err := m.RemoveConfig(ctx, sub, id); err != nil {
		t.Fatal(err)
	}
	check("A B C N", "A", "a")
}

func TestDeletingAnEdit(t *testing.T) {
	ctx := context.Background()
	m, p, sub, ids := reorderable(t, "A B")
	if _, err := m.RemoveConfig(ctx, sub, ids["A"]); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a provider's server: %v", err)
	}
	if _, err := m.RemoveConfig(ctx, sub, "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a server that is gone: %v", err)
	}
	wantListing(t, m, sub, "A B")

	mine := edit(t, m, sub, ids["A"], outboundJSON("A", "mine.example.com", ""))
	// The provider's version is the one in use.
	if err := m.SetActive(server(t, m, sub, mine.EditedFrom).Active(sub)); err != nil {
		t.Fatal(err)
	}
	changes := 0
	m.OnChange = func(context.Context) { changes++ }
	removed, err := m.RemoveConfig(ctx, sub, mine.ID)
	if err != nil || removed.Address != "mine.example.com" || changes != 1 {
		t.Fatalf("removed %+v, %v, %d changes", removed, err, changes)
	}
	wantListing(t, m, sub, "A B")
	if a, err := m.Active(); err != nil || a.ConfigID != ids["A"] || !strings.Contains(string(a.Outbound), "a.example.com") {
		t.Fatalf("selection = %+v, %v", a, err)
	}
	refresh(t, m, p, sub, "A B")
	wantListing(t, m, sub, "A B")

	// With no provider's version left, a selected one goes on from its copy.
	mine = edit(t, m, sub, ids["A"], outboundJSON("A", "mine.example.com", ""))
	refresh(t, m, p, sub, "B")
	if _, err := m.RemoveConfig(ctx, sub, mine.ID); err != nil {
		t.Fatal(err)
	}
	wantListing(t, m, sub, "B")
	if a, err := m.Active(); err != nil || !strings.Contains(string(a.Outbound), "mine.example.com") {
		t.Fatalf("selection = %+v, %v", a, err)
	}
}

// What names a server that is gone goes by the provider's names. An edited one stands in for
// none, whatever the person calls it.
func TestAnEditReplacesNoOtherServer(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B Gone")
	edit(t, m, sub, ids["A"], outboundJSON("Gone", "mine.example.com", ""))
	gone := server(t, m, sub, ids["Gone"]).Active(sub)
	s := refresh(t, m, p, sub, "A B")
	if c, ok := m.Find(sub, ids["Gone"], "Gone"); ok {
		t.Fatalf("a rule pinned to a server that is gone moved to %+v", c)
	}
	if c, ok := activeReplacement(gone, s.Configs); ok {
		t.Fatalf("the selection moved to %+v", c)
	}
	if c, ok := m.Find(sub, "gone", "A"); !ok || c.Edited() || c.Address != "a.example.com" {
		t.Fatalf("by its provider's name: %+v, %v", c, ok)
	}
}

func TestARefusedOrStaleEditChangesNothing(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B")
	id := ids["A"]
	for _, doc := range []string{"", "{", "[]", `{"protocol":"nope"}`, "[" + outboundJSON("A", "x.example.com", "") + "]"} {
		if _, _, err := m.Edit(sub, id, nil, []byte(doc), ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", doc, err)
		}
	}
	doc := []byte(outboundJSON("A", "mine.example.com", ""))
	opened := server(t, m, sub, id).ContentID()
	if _, _, err := m.Edit(sub, "gone", nil, doc, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("a server that is gone: %v", err)
	}

	// A refresh while the first edit is being checked.
	prev, next, err := m.Edit(sub, id, nil, doc, opened)
	if err != nil {
		t.Fatal(err)
	}
	refresh(t, m, p, sub, "A@new B")
	if err := m.Replace(sub, prev, next); !errors.Is(err, ErrChanged) {
		t.Errorf("over a newer version: %v", err)
	}
	if _, _, err := m.Edit(sub, id, nil, doc, opened); !errors.Is(err, ErrChanged) {
		t.Errorf("opened before the refresh: %v", err)
	}
	wantListing(t, m, sub, "A@new B")
}

// The daemon puts an edit that it can't run back: that leaves no second server.
func TestPuttingAnEditBack(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B")
	id := ids["A"]
	mustMoveServers(t, m, sub, "", id)
	swap := func(doc string) (back func() error) {
		t.Helper()
		prev, next, err := m.Edit(sub, id, nil, []byte(doc), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Replace(sub, prev, next); err != nil {
			t.Fatal(err)
		}
		return func() error { return m.Replace(sub, next, prev) }
	}
	before := document(t, server(t, m, sub, id))
	back := swap(outboundJSON("A", "mine.example.com", ""))
	wantListing(t, m, sub, "B A*@mine A")
	if err := back(); err != nil {
		t.Fatal(err)
	}
	if s := wantListing(t, m, sub, "B A"); s.Configs[1].ID != id {
		t.Fatalf("server = %+v", s.Configs[1])
	}

	// The provider changed it meanwhile: that is its version now.
	back = swap(outboundJSON("A", "mine.example.com", ""))
	refresh(t, m, p, sub, "A@new B")
	if err := back(); err != nil {
		t.Fatal(err)
	}
	wantListing(t, m, sub, "B A@new")

	refresh(t, m, p, sub, "A B")
	swap(outboundJSON("A", "mine.example.com", ""))
	back = swap(before) // the provider's own document ends an edit
	wantListing(t, m, sub, "B A")
	if err := back(); err != nil {
		t.Fatal(err)
	}
	wantListing(t, m, sub, "B A*@mine A")
}

func TestSavingWhatTheProviderHasIsNoEdit(t *testing.T) {
	m, _, sub, ids := reorderable(t, "A B")
	var spaced bytes.Buffer // as the app opens it
	if err := json.Indent(&spaced, []byte(document(t, server(t, m, sub, ids["A"]))), "", "  "); err != nil {
		t.Fatal(err)
	}
	edit(t, m, sub, ids["A"], spaced.String())
	wantListing(t, m, sub, "A B")
	edit(t, m, sub, ids["A"], outboundJSON("A", "mine.example.com", ""))
	if c := edit(t, m, sub, ids["A"], spaced.String()); c.Edited() || c.ID != ids["A"] {
		t.Fatalf("server = %+v", c)
	}
	wantListing(t, m, sub, "A B")
}

// An older daemon has no EditedFrom: it drops the mark when it writes the file, and takes both
// for the provider's. Its refresh then leaves what the provider has.
func TestEditsInAnOlderDaemon(t *testing.T) {
	m, p, sub, ids := reorderable(t, "A B")
	edit(t, m, sub, ids["A"], outboundJSON("A", "mine.example.com", ""))
	m.mu.Lock()
	s, err := m.load(sub)
	if err != nil {
		t.Fatal(err)
	}
	for i := range s.Configs {
		s.Configs[i].EditedFrom = ""
	}
	err = m.save(s)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	wantListing(t, m, sub, "A@mine A B")
	refresh(t, m, p, sub, "A B")
	wantListing(t, m, sub, "A B")
	if c, ok := m.Find(sub, ids["A"], "A"); !ok || c.Address != "a.example.com" {
		t.Fatalf("a pinned rule goes to %+v, %v", c, ok)
	}
}

// Several servers can share the document a provider sent. Each is edited alone, and stays as
// it is when another one is.
func TestEditingAServerOfASharedDocument(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, `{"outbounds":[`+outboundJSON("A", "a.example.com", "")+`,`+outboundJSON("B", "b.example.com", "")+`]}`)
	for _, c := range s.Configs {
		doc := document(t, c)
		if _, err := parseEdited([]byte(doc)); err != nil {
			t.Fatalf("%s can't be saved as it was opened: %v\n%s", c.Name, err, doc)
		}
		if prev, next, err := m.Edit(s.ID, c.ID, nil, []byte(doc), ""); err != nil || next.Edited() || next.Name != prev.Name {
			t.Fatalf("saving it unchanged made an edit: %+v, %v", next, err)
		}
	}
	last := len(s.Configs) - 1
	got := edit(t, m, s.ID, s.Configs[last].ID, strings.Replace(document(t, s.Configs[last]), "example.com", "example.org", 1))
	if !strings.HasSuffix(got.Address, "example.org") {
		t.Fatalf("edited = %+v", got)
	}
	m = restarted(t, m)
	if theirs := server(t, m, s.ID, got.EditedFrom); !sameJSON(theirs.SourceJSON, s.Configs[last].SourceJSON) {
		t.Fatalf("the provider's document is lost: %s", theirs.SourceJSON)
	}
	copied := duplicate(t, m, s.ID, got.ID)
	if copied.Edited() || copied.Address != got.Address {
		t.Fatalf("copy = %+v", copied)
	}
}

// A balanced profile is renamed by its remarks, and its settings stay.
func TestEditingAProfile(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, "["+balancedProfile("Pool", "a.example.com", "b.example.com")+"]")
	c := s.Configs[0]
	got := edit(t, m, s.ID, c.ID, strings.Replace(document(t, c), `"Pool"`, `"My pool"`, 1))
	if got.Name != "My pool" || got.ContentID() != c.ContentID() || server(t, m, s.ID, got.EditedFrom).Name != "Pool" {
		t.Fatalf("renamed = %+v", got)
	}
}

// A setup that refreshes a subscription leaves edits as a refresh does.
func TestEditsInADraft(t *testing.T) {
	ctx := context.Background()
	m, p, sub, ids := reorderable(t, "A B")
	edit(t, m, sub, ids["A"], outboundJSON("Home", "mine.example.com", ""))
	journal := filepath.Join(filepath.Dir(m.activePath), "undo.json")
	p.set(serverList("A@new B"), http.StatusOK)
	for _, want := range []string{"Home*@mine A B", "Home*@mine A@new B"} {
		d, err := m.Draft()
		if err != nil {
			t.Fatal(err)
		}
		var f *Fetched
		if strings.Contains(want, "new") {
			if f, err = m.Fetch(ctx, p.srv.URL); err != nil {
				t.Fatal(err)
			}
		}
		d.Alter(sub, "Renamed", p.srv.URL, 0, f)
		if c, ok := d.Find(sub, "gone", "A"); !ok || c.Edited() {
			t.Fatalf("by its provider's name: %+v, %v", c, ok)
		}
		if c, ok := d.Find(sub, "gone", "Home"); ok {
			t.Fatalf("by the person's name: %+v", c)
		}
		if err := m.Commit(d, journal, nil); err != nil {
			t.Fatal(err)
		}
		m = restarted(t, m)
		wantListing(t, m, sub, want)
	}
}
