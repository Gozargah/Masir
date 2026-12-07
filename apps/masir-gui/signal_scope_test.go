package main

import (
	"testing"
	"time"
)

// A traffic sample is shown in the footer and nowhere else. It must repaint
// those labels without rebuilding the rules list or its header.
func TestTrafficSampleDoesNotRebuildTheRulesList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	a.down, a.up = 120<<10, 8<<10
	bump(a.uiTraffic)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a traffic sample made %d new nodes; it rebuilt more than the footer", made)
	}
	if after.Painted == before.Painted {
		t.Fatal("the traffic labels did not repaint")
	}
}

// A status revision refetches the lists. When the daemon returns the same
// rules, their view stays made instead of being rebuilt row by row.
func TestUnchangedRuleRefetchDoesNotRebuildTheRulesList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	a.refreshLists()
	tt.Advance(100 * time.Millisecond)
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("an unchanged rule refetch made %d new nodes", made)
	}
}

// Rebuilding a row destroys the engine's tooltip for its button (the tip is
// keyed by node). A traffic sample must not rebuild the servers list, so the
// latency tooltip stays up.
func TestTrafficSampleKeepsTheLatencyTooltip(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(5)...)
	a := newTestApp(f)
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if err := tt.Hover("Test latency"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(800 * time.Millisecond)
	shown := func() bool {
		for _, s := range tt.Texts() {
			if s == "Click to test latency" {
				return true
			}
		}
		return false
	}
	if !shown() {
		t.Fatal("latency tooltip did not show")
	}
	a.down, a.up = 120<<10, 8<<10
	bump(a.uiTraffic)
	tt.Frame()
	if !shown() {
		t.Fatal("a traffic sample hid the latency tooltip")
	}
}
