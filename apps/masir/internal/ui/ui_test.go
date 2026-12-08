package ui

import (
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWidth(t *testing.T) {
	for s, want := range map[string]int{
		"abc":               3,
		"🇮🇷 Iran":           7, // a flag is two regional indicators, 2 columns
		"سلام":              4,
		"\x1b[32mok\x1b[0m": 2,
		"日本":                4,
		"é":                1, // combining accent
	} {
		if got := Width(s); got != want {
			t.Errorf("Width(%q) = %d, want %d", s, got, want)
		}
	}
	if got := Truncate("\x1b[1mhello world\x1b[0m", 6); Width(got) != 6 {
		t.Errorf("Truncate width = %d (%q)", Width(got), got)
	}
}

func TestTreeAlignsMultilineValues(t *testing.T) {
	got := plain(Tree([][2]string{
		{"A", "one\ntwo"},
		{"Long", "x"},
	}))
	want := "├─ A:    one\n" + strings.Repeat(" ", 9) + "two\n└─ Long: x"
	if got != want {
		t.Fatalf("Tree multiline =\n%q\nwant\n%q", got, want)
	}
	// An empty label puts the value straight after the branch, and its
	// continuation lines stay there.
	if got, want := plain(Tree([][2]string{{"", "a\nb"}})), "└─ a\n   b"; got != want {
		t.Fatalf("Tree empty label = %q, want %q", got, want)
	}
}

func TestLiveGroupsAndHide(t *testing.T) {
	live := NewLive(
		LiveRow{Label: "Connection", Header: true},
		LiveRow{Label: "Daemon", Idle: "checking"},
		LiveRow{Label: "Versions", Idle: "checking"},
		LiveRow{Label: "Network", Header: true},
		LiveRow{Label: "Tunnel", Idle: "checking"},
	)
	live.Set(1, Green("✔")+" ok")
	live.Set(2, Dim("–")+" skipped")
	live.Hide(2) // not verbose: the skipped row and its space disappear
	live.Set(4, Red("✖")+" no gateway\n"+Dim("fix  reconnect"))
	got := plain(strings.Join(live.render(), "\n"))
	want := "Connection\n└─ Daemon: ✔ ok\n\nNetwork\n└─ Tunnel: ✖ no gateway\n" +
		strings.Repeat(" ", 11) + "fix  reconnect"
	if got != want {
		t.Fatalf("render =\n%q\nwant\n%q", got, want)
	}
}

func TestLiveStatusLine(t *testing.T) {
	live := NewLiveWithStatus(
		func(int) string { return "Masir Doctor  dev build   checking 0/1" },
		LiveRow{Label: "Connection", Header: true},
		LiveRow{Label: "Daemon", Idle: "checking"},
	)
	live.Set(1, Green("✔")+" running")
	lines := live.render()
	got := plain(strings.Join(lines, "\n"))
	if !strings.HasPrefix(got, "Masir Doctor  dev build   checking 0/1") {
		t.Fatalf("status line missing: %q", got)
	}
	if plain(lines[2]) != "Connection" {
		t.Fatalf("heading = %q, want a plain heading", plain(lines[2]))
	}
	if plain(lines[3]) != "└─ Daemon: ✔ running" {
		t.Fatalf("row = %q", plain(lines[3]))
	}
}

func TestLiveStackedRows(t *testing.T) {
	live := NewLive(
		LiveRow{Label: "Daemon", Stack: true},
		LiveRow{Label: "Xray core", Stack: true},
	)
	live.Set(0, Green("✔")+" running")
	live.Set(1, Green("✔")+" v26.11.9\n"+Dim("core"))
	got := plain(strings.Join(live.render(), "\n"))
	want := "├─ Daemon\n│  ✔ running\n└─ Xray core\n   ✔ v26.11.9\n   core"
	if got != want {
		t.Fatalf("stacked render =\n%q\nwant\n%q", got, want)
	}
}

func newTestPicker(multi bool) *Picker {
	return NewPicker(PickParams{
		Message: "pick", Multi: multi, AddCustom: true,
		Validate: func(v string) error {
			if v == "bad" {
				return os.ErrInvalid
			}
			return nil
		},
		Groups: []PickGroup{
			{Label: "Fruit", Items: []PickItem{{Value: "apple", Label: "Apple"}, {Value: "pear", Label: "Pear"}}},
			{Label: "Veg", Items: []PickItem{{Value: "kale", Label: "Kale", Search: "leafy"}}},
		},
	})
}

func keys(pk *Picker, ks ...key) (bool, []string, error) {
	for _, k := range ks {
		if done, vals, err := pk.handle(k); done {
			return done, vals, err
		}
	}
	return false, nil, nil
}

func typed(s string) []key {
	var out []key
	for _, r := range s {
		out = append(out, key{r: r})
	}
	return out
}

func TestPickerSingle(t *testing.T) {
	pk := newTestPicker(false)
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)

	// Down then Enter picks the second item; Right jumps to the next group.
	if _, vals, _ := keys(pk, key{name: "down"}, key{name: "enter"}); !slices.Equal(vals, []string{"pear"}) {
		t.Fatalf("got %v, want pear", vals)
	}
	pk = newTestPicker(false)
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)
	if _, vals, _ := keys(pk, key{name: "right"}, key{name: "enter"}); !slices.Equal(vals, []string{"kale"}) {
		t.Fatalf("group jump got %v, want kale", vals)
	}

	// The filter also matches Search text.
	pk = newTestPicker(false)
	if _, vals, _ := keys(pk, append(typed("leaf"), key{name: "enter"})...); !slices.Equal(vals, []string{"kale"}) {
		t.Fatalf("filter got %v", vals)
	}

	// Esc clears a filter first, then cancels.
	pk = newTestPicker(false)
	keys(pk, typed("zz")...)
	if done, _, _ := keys(pk, key{name: "esc"}); done || len(pk.filter) != 0 {
		t.Fatal("first Esc should only clear the filter")
	}
	if _, _, err := keys(pk, key{name: "esc"}); !IsCancel(err) {
		t.Fatalf("second Esc should cancel, got %v", err)
	}
}

func TestPickerMultiAndCustom(t *testing.T) {
	pk := newTestPicker(true)
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)
	keys(pk, key{name: "space"}, key{name: "down"}, key{name: "space"}) // apple, pear
	keys(pk, typed("bad")...)
	keys(pk, key{name: "enter"}) // the add row rejects it
	if pk.errMsg == "" || slices.Contains(pk.order, "bad") {
		t.Fatalf("invalid typed value should be refused: err=%q order=%v", pk.errMsg, pk.order)
	}
	keys(pk, key{name: "clear"})
	keys(pk, typed("fig")...)
	keys(pk, key{name: "enter"}) // adds fig, clears the filter
	_, vals, _ := keys(pk, key{name: "enter"})
	if !slices.Equal(vals, []string{"apple", "pear", "fig"}) {
		t.Fatalf("got %v", vals)
	}
}

func TestParseKeys(t *testing.T) {
	got := parseKeys([]byte("\x1b[A\x1b[6~a\x7f\r\x1b"))
	want := []string{"up", "pgdn", "", "backspace", "enter", "esc"}
	if len(got) != len(want) {
		t.Fatalf("got %d keys: %+v", len(got), got)
	}
	for i, k := range got {
		if k.name != want[i] {
			t.Errorf("key %d = %q, want %q", i, k.name, want[i])
		}
	}
}

func TestPickerKeysAndSlashFilter(t *testing.T) {
	var ran []string
	pk := NewPicker(PickParams{
		Message: "pick",
		Groups:  []PickGroup{{Items: []PickItem{{Value: "a", Label: "Alpha"}, {Value: "l", Label: "Lima"}}}},
		Keys:    []PickKey{{Key: 'l', Help: "l retest", Run: func(v string) { ran = append(ran, v) }}},
	})
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)

	keys(pk, key{r: 'l'}) // a shortcut, not a filter
	if len(pk.filter) != 0 || !slices.Equal(ran, []string{"a"}) {
		t.Fatalf("filter=%q ran=%v; want the shortcut on the cursor's item", string(pk.filter), ran)
	}
	keys(pk, key{r: '/'}, key{r: 'l'}, key{r: 'i'}) // now letters filter
	if string(pk.filter) != "li" || len(ran) != 1 {
		t.Fatalf("filter=%q ran=%v; after / letters should filter", string(pk.filter), ran)
	}
	if _, vals, _ := keys(pk, key{name: "enter"}); !slices.Equal(vals, []string{"l"}) {
		t.Fatalf("got %v, want the filtered match", vals)
	}

	pk = NewPicker(PickParams{Message: "pick", Groups: []PickGroup{{Items: []PickItem{{Value: "a", Label: "A"}}}},
		Keys: []PickKey{{Key: 'l', Run: func(string) {}}}})
	keys(pk, key{r: '/'})
	if done, _, _ := keys(pk, key{name: "esc"}); done || pk.typing {
		t.Fatal("Esc should leave filter mode before it cancels")
	}
}

func TestVisualKeepsColorCodesAndLines(t *testing.T) {
	t.Setenv("CLACK_RTL", "1")
	name := "سلام"
	plain := Visual(name)
	if plain == name {
		t.Fatal("RTL text should be reordered when bidi shaping is on")
	}
	colored := Visual("\x1b[36m" + name + "\x1b[39m done")
	if colored != "\x1b[36m"+plain+"\x1b[39m done" {
		t.Fatalf("color codes must pass through untouched: %q", colored)
	}
	if got := Visual(name + "\nok"); got != plain+"\nok" {
		t.Fatalf("each line is reordered on its own: %q", got)
	}
	if Visual("plain ascii") != "plain ascii" {
		t.Fatal("left-to-right text is unchanged")
	}
}

func TestBoldAllUndimsSoBoldLasts(t *testing.T) {
	got := boldAll("name  \x1b[2mvless\x1b[22m \x1b[32m(active)\x1b[39m  \x1b[33m770ms\x1b[39m")
	if strings.Contains(got, "\x1b[2m") || strings.Count(got, "\x1b[22m") > 1 {
		t.Errorf("dim codes inside would end the bold early: %q", got)
	}
	if !strings.Contains(got, "\x1b[32m(active)\x1b[39m") || !strings.Contains(got, "\x1b[33m770ms\x1b[39m") {
		t.Errorf("colors must survive: %q", got)
	}
}

func TestPickerSearchesMoreLazily(t *testing.T) {
	var loads atomic.Int32
	pk := NewPicker(PickParams{
		Message: "Which websites?", Multi: true,
		Groups: []PickGroup{{Label: "Sites", Items: []PickItem{{Value: "geosite:google", Label: "Google"}}}},
		More: &PickSource{Label: "More in geosite.dat", Load: func() ([]PickItem, error) {
			loads.Add(1)
			return []PickItem{
				{Value: "geosite:google", Label: "Google"}, // also listed above: not repeated
				{Value: "geosite:category-ai-chat-!cn", Label: "AI chat (outside China)"},
				{Value: "geosite:category-ai-cn", Label: "AI (China)"},
				{Value: "geosite:aixcoder", Label: "Aixcoder"},
			}, nil
		}},
	})
	pk.rows()
	if loads.Load() != 0 {
		t.Fatal("nothing should load before the user types")
	}
	keys(pk, typed("aichat")...) // searches are typed without spaces: space selects
	deadline := time.Now().Add(2 * time.Second)
	for {
		pk.mu.Lock()
		loaded := pk.more.loaded
		pk.mu.Unlock()
		if loaded || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var got []string
	for _, r := range pk.rows() {
		if r.kind == rowItem {
			got = append(got, r.item.Value)
		}
	}
	if !slices.Equal(got, []string{"geosite:category-ai-chat-!cn"}) || loads.Load() != 1 {
		t.Fatalf("\"aichat\" found %v (loads %d); want just the AI chat category, loaded once", got, loads.Load())
	}

	// Space selects the match, as in every list; after the search is cleared, the pick
	// stays listed so it can be seen and deselected.
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)
	keys(pk, key{name: "space"}, key{name: "clear"})
	if !pk.selected["geosite:category-ai-chat-!cn"] {
		t.Fatal("space should select the match")
	}
	if !slices.ContainsFunc(pk.rows(), func(r row) bool { return r.item.Value == "geosite:category-ai-chat-!cn" }) {
		t.Fatal("a selected search result must stay listed after the search is cleared")
	}
	if pk.labelFor("geosite:category-ai-chat-!cn") != "AI chat (outside China)" {
		t.Error("the summary should name it by its label")
	}

	// A search hit that's also in the groups is selected there, not listed twice.
	keys(pk, typed("google")...)
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)
	keys(pk, key{name: "space"})
	if !pk.selected["geosite:google"] || slices.ContainsFunc(pk.custom, func(it PickItem) bool { return it.Value == "geosite:google" }) {
		t.Errorf("google should be selected in its group without a copy among custom items: %+v", pk.custom)
	}
}

// A loader can complete after a render reads its old state but before that
// render publishes its cache. Its invalidation must survive cache publication.
func TestPickerKeepsInvalidationDuringRowBuild(t *testing.T) {
	pk := NewPicker(PickParams{More: &PickSource{Label: "More"}})
	pk.filter = []rune("aichat")
	pk.rowsWith(func() []row {
		old := pk.buildRows()
		pk.mu.Lock()
		pk.more.loaded = true
		pk.more.items = []PickItem{{Value: "geosite:category-ai-chat", Label: "AI chat"}}
		pk.rowsDirty = true
		pk.mu.Unlock()
		return old
	})
	if !slices.ContainsFunc(pk.rows(), func(r row) bool { return r.kind == rowItem && r.item.Value == "geosite:category-ai-chat" }) {
		t.Fatal("completed source load was hidden by stale cached rows")
	}
}
