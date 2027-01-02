package rulename

import (
	"slices"
	"strings"
	"testing"
)

func TestNewNumbersTwins(t *testing.T) {
	var have []string
	taken := func(n string) bool { return slices.Contains(have, n) }
	for _, want := range []string{"telegram-proxy", "telegram-proxy-2", "telegram-proxy-3"} {
		if got := New("Telegram", "proxy", taken); got != want {
			t.Fatalf("New = %q, want %q", got, want)
		}
		have = append(have, want)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"🇮🇷 Iranian websites-direct": "iranian-websites-direct",
		"10.0.0.0/8-direct":          "10-0-0-0-8-direct",
		"مثال-proxy":                 "proxy",
		"مثال":                       "rule",
		"masir-x":                    "rule-masir-x",
		"masir-":                     "rule-masir",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	long := Slug(strings.Repeat("very-long.example.com ", 5))
	if len(long) > longest || strings.HasSuffix(long, "-") {
		t.Errorf("a long name was not cut cleanly: %q", long)
	}
}
