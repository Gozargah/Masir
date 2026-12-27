package ui

import (
	"strings"
	"testing"
)

func TestDrawnRowsCountWrappedLines(t *testing.T) {
	d := drawnLines([]string{"", "short", strings.Repeat("x", 99), Red(strings.Repeat("سل", 30))})
	for _, tc := range []struct{ width, want int }{{100, 4}, {60, 5}, {50, 6}, {30, 8}} {
		if got := d.rows(tc.width); got != tc.want {
			t.Errorf("at %d columns: %d rows, want %d", tc.width, got, tc.want)
		}
	}
	if got := drawn(nil).rows(80); got != 0 {
		t.Errorf("nothing drawn takes %d rows", got)
	}
}

func TestToFirstRow(t *testing.T) {
	for n, want := range []string{"", "\r", "\r\x1b[1A", "\r\x1b[2A"} {
		if got := toFirstRow(n); got != want {
			t.Errorf("toFirstRow(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestProgressLineFitsTheTerminal(t *testing.T) {
	bar := strings.Repeat(progressFill, 12)
	const label, stats = "Downloading geosite.dat", "42% 11.8 MB/28.1 MB · 2.1 MB/s · ETA 11s"
	for w := 1; w <= 120; w++ {
		line := progressLine("◒", label, bar, stats, w)
		if Width(line) > w {
			t.Fatalf("at %d columns the line takes %d: %q", w, Width(line), line)
		}
	}
	if got := progressLine("◒", label, bar, stats, 100); !strings.Contains(got, label) || !strings.Contains(got, bar) {
		t.Errorf("a wide line lost something: %q", got)
	}
	// 60 columns: the numbers matter more than the bar.
	if got := progressLine("◒", label, bar, stats, 59); !strings.Contains(got, stats) || strings.Contains(got, bar) {
		t.Errorf("a narrow line should drop the bar: %q", got)
	}
}
