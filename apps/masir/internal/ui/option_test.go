package ui

import "testing"

func TestOptionsFitOneRow(t *testing.T) {
	const label, hint = "DNS over HTTPS  https://1.1.1.1/dns-query", "resolves names, through the proxy"
	for w := 12; w <= 120; w++ {
		l, h := fitOption(label, hint, w)
		row := "│ ● " + l
		if h != "" {
			row += " (" + h + ")"
		}
		if Width(row) >= w {
			t.Fatalf("at %d columns the row takes %d: %q", w, Width(row), row)
		}
	}
	if l, h := fitOption(label, hint, 100); l != label || h != hint {
		t.Errorf("a wide terminal lost something: %q %q", l, h)
	}
}
