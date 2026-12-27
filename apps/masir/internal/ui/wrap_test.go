package ui

import (
	"strings"
	"testing"
)

func TestWrap(t *testing.T) {
	for _, tc := range []struct {
		in   string
		w    int
		want string
	}{
		{"short", 10, "short"},
		{"one two three", 8, "one two\nthree"},
		{"one two three", 0, "one two three"},
		{"first line\nsecond", 7, "first\nline\nsecond"},
		{"https://example.com/a/very/long/link", 10, "https://example.com/a/very/long/link"},
		{"see https://example.com/long now", 12, "see\nhttps://example.com/long\nnow"},
		{"  - indented on purpose", 10, "  - indented on purpose"},
		{"سلام دنیای بزرگ", 10, "سلام دنیای\nبزرگ"},
	} {
		if got := Wrap(tc.in, tc.w); got != tc.want {
			t.Errorf("Wrap(%q, %d) = %q, want %q", tc.in, tc.w, got, tc.want)
		}
	}
	colored := "\x1b[31mone two\x1b[0m three"
	if got := Wrap(colored, 8); got != "\x1b[31mone two\x1b[0m\nthree" {
		t.Errorf("escapes counted as text: %q", got)
	}
}

func TestTreeWrapsValuesUnderThemselves(t *testing.T) {
	got := tree([][2]string{{"Mode", "TUN"}, {"Fallback", "Proxy, unmatched traffic goes through the active proxy"}}, 40)
	want := "├─ Mode:     TUN\n" +
		"└─ Fallback: Proxy, unmatched traffic\n" +
		"             goes through the active\n" +
		"             proxy"
	if plain := StripANSI(got); plain != want {
		t.Errorf("got:\n%s\nwant:\n%s", plain, want)
	}
	for _, line := range strings.Split(StripANSI(got), "\n") {
		if Width(line) > 40 {
			t.Errorf("too wide: %q", line)
		}
	}
}

func TestFilterIgnoresInternalIDs(t *testing.T) {
	item := PickItem{Value: "f0a25/9d25", Label: "Node 005"}
	q := words("node 25")
	if !matchWords(q, item) {
		t.Fatal("the test no longer matches the value")
	}
	item.Opaque = true
	if matchWords(q, item) {
		t.Error("a server matched by its hidden id")
	}
}
