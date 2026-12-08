package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
)

func TestDoctorLayoutGroupsChecksByName(t *testing.T) {
	// Linux appends System checks and then Network checks after the base list,
	// so groups arrive in non-contiguous runs. The layout must still emit one
	// heading per name and keep each group's checks together.
	checks := []doctor.Check{
		{Title: "Daemon", Group: "Connection"},
		{Title: "Tunnel", Group: "Network"},
		{Title: "Rules", Group: "System"},
		{Title: "SELinux", Group: "System"},
		{Title: "Route", Group: "Network"},
		{Title: "IPv6", Group: "Network"},
	}
	lay := newDoctorLayout(checks)

	var headings []string
	var rows []string
	for _, row := range lay.rows {
		if row.Header {
			headings = append(headings, row.Label)
			continue
		}
		rows = append(rows, row.Label)
	}
	if want := []string{"Connection", "Network", "System"}; !slices.Equal(headings, want) {
		t.Fatalf("headings = %v, want %v", headings, want)
	}
	if want := []string{"Daemon", "Tunnel", "Route", "IPv6", "Rules", "SELinux"}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %v, want %v", rows, want)
	}
	for i, c := range checks {
		if got := lay.rows[lay.rowOf[i]].Label; got != c.Title {
			t.Errorf("rowOf[%d] points at %q, want %q", i, got, c.Title)
		}
	}
	// A group's widest title is one width, not one width per contiguous run.
	if lay.titleWidth[1] != ui.Width("Tunnel") || lay.titleWidth[4] != ui.Width("Tunnel") {
		t.Errorf("Network title widths = %d/%d, want the group's widest title", lay.titleWidth[1], lay.titleWidth[4])
	}
}

func TestFixLinesKeepsCommandsWhole(t *testing.T) {
	fix := "Disconnect and reconnect: `masir disconnect` then `masir connect`. " +
		"If that does not stick, look at `masir logs --level error`."
	lines := fixLines(fix, 40)
	joined := ui.StripANSI(strings.Join(lines, "\n"))
	for _, command := range []string{"masir disconnect", "masir connect", "masir logs --level error"} {
		if !strings.Contains(joined, command) {
			t.Errorf("command %q split or missing:\n%s", command, joined)
		}
	}
	if strings.Contains(joined, "`") {
		t.Errorf("backticks leaked into the fix: %q", joined)
	}
	if got := ui.StripANSI(strings.Join(fixLines("Run `masir connect`.", 40), "\n")); got != "Run masir connect." {
		t.Errorf("punctuation after a command = %q", got)
	}
	for _, line := range lines {
		if ui.Width(line) > 40 {
			t.Errorf("line over width: %q", line)
		}
	}
}

func TestDoctorResultTextUsesSummary(t *testing.T) {
	got := ui.StripANSI(doctorResultText(doctor.Result{
		State:   doctor.OK,
		Detail:  "The daemon is running and answers.",
		Summary: "running",
	}, 12, false))
	if got != "✔ running" {
		t.Fatalf("summary = %q, want the compact form", got)
	}
	got = ui.StripANSI(doctorResultText(doctor.Result{
		State:  doctor.Fail,
		Detail: "Something is broken.",
		Fix:    "Run `masir connect`.",
	}, 12, false))
	if got != "✖ Something is broken." {
		t.Fatalf("failure = %q, want the full detail and no fix", got)
	}
}
