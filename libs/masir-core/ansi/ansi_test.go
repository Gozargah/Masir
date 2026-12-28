package ansi

import "testing"

func TestStrip(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "",
		"plain سلام":                    "plain سلام",
		"\x1b[31mred\x1b[0m and \x1b7x": "red and x",
		"cut \x1b[31":                   "cut ",
		"cut \x1b":                      "cut ",
	} {
		if got := Strip(in); got != want {
			t.Errorf("Strip(%q) = %q, want %q", in, got, want)
		}
	}
}
