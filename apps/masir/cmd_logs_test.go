package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

func TestLogTimeNamesAnotherDay(t *testing.T) {
	now := time.Date(2026, 3, 10, 0, 5, 0, 0, time.Local)
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{now.Add(-time.Minute), "00:04:00"},
		{now.Add(-10 * time.Minute), "2026-03-09 23:55:00"},
		{now.AddDate(-1, 0, 0), "2025-03-10 00:05:00"},
	} {
		if got := logTime(tc.at, now); got != tc.want {
			t.Errorf("logTime(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
}

func TestLogsDateOlderEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AppData", home)
	alive := daemonAliveFn
	daemonAliveFn = func() bool { return false }
	t.Cleanup(func() { daemonAliveFn = alive })
	dir, err := paths.ConfigDirNoCreate()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.AddDate(0, 0, -2)
	for _, at := range []time.Time{old, now} {
		if err := diagnostics.Append(filepath.Join(dir, "masir-cli.log"), diagnostics.Entry{Time: at, Component: "cli", Level: "error", Action: "Test", Detail: "failed"}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := captureCommandOutput(t, func() error { return cmdLogs(args{flags: map[string][]string{"follow": {"false"}}}) })
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(ui.StripANSI(out)), "\n")
	if len(lines) != 3 { // the first says that the daemon is offline
		t.Fatalf("output = %q, want two entries", out)
	}
	if want := old.Format("2006-01-02 15:04:05 "); !strings.HasPrefix(lines[1], want) {
		t.Errorf("the older entry is %q, want it to start with %q", lines[1], want)
	}
	if want := now.Format("15:04:05 "); !strings.HasPrefix(lines[2], want) {
		t.Errorf("today's entry is %q, want it to start with %q", lines[2], want)
	}
}
