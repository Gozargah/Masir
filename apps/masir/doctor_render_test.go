package main

import (
	"strings"
	"testing"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
)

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
