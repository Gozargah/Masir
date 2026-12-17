package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestErrorPropsNoRawMessage(t *testing.T) {
	props := errorProps(fail("secret.example.com: permission denied"))
	if props["error_kind"] != "permission_denied" {
		t.Fatalf("kind = %v", props["error_kind"])
	}
	if _, ok := props["error_message"]; ok {
		t.Fatal("CLI errors must not send raw messages")
	}
}

func isolatedConfigDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("APPDATA", root)
	dir, err := paths.ConfigDirNoCreate()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCLIOfflineConsentGateFailsClosed(t *testing.T) {
	dir := isolatedConfigDir(t)
	oldVersion := version
	version = "0.1.3"
	t.Cleanup(func() { version = oldVersion })
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")

	if analyticsEnabledCLI() {
		t.Fatal("missing settings.json did not fail closed for enabled gate")
	}
	if analyticsAllowedCLI() {
		t.Fatal("spooling allowed before notice or settings")
	}
	if err := analytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	if analyticsAllowedCLI() {
		t.Fatal("missing settings.json did not fail closed")
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !analyticsAllowedCLI() {
		t.Fatal("valid consent denied")
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{invalid`), 0o600); err != nil {
		t.Fatal(err)
	}
	if analyticsAllowedCLI() {
		t.Fatal("malformed settings.json did not fail closed")
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if analyticsAllowedCLI() {
		t.Fatal("explicit opt-out allowed spooling")
	}
}

func TestCLIPanicEventCarriesCLIOriginVersion(t *testing.T) {
	dir := isolatedConfigDir(t)
	oldVersion := version
	version = "2.3.4"
	t.Cleanup(func() { version = oldVersion })
	oldDaemon := eventRunningDaemon
	eventRunningDaemon = func() (pb.DaemonServiceClient, bool) { return nil, false }
	t.Cleanup(func() { eventRunningDaemon = oldDaemon })
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "on")
	if err := analytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	captureEvent("cli_panic", cliPanicProps("boom", []byte("goroutine 1\nmain.main()\n")))
	entries, err := os.ReadDir(analytics.SpoolDir(dir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("spool entries = %v, err = %v; want one spooled event", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(analytics.SpoolDir(dir), entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var ev analytics.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Event != "cli_panic" {
		t.Fatalf("event = %q", ev.Event)
	}
	for key, want := range map[string]string{
		"component":          "cli",
		"app_version":        "2.3.4",
		"origin_component":   "cli",
		"origin_app_version": "2.3.4",
	} {
		if got, _ := ev.Properties[key].(string); got != want {
			t.Errorf("%s = %v, want %q", key, ev.Properties[key], want)
		}
	}
	if fp, _ := ev.Properties["stack_fingerprint"].(string); fp == "" {
		t.Errorf("stack_fingerprint missing: %v", ev.Properties)
	}
}

func TestAnalyticsNoticeMarkedOnlyAfterRendering(t *testing.T) {
	dir := isolatedConfigDir(t)
	oldVersion := version
	version = "0.1.3"
	t.Cleanup(func() { version = oldVersion })
	oldNote, oldMark := analyticsNote, markAnalyticsNotice
	t.Cleanup(func() {
		analyticsNote = oldNote
		markAnalyticsNotice = oldMark
	})
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")

	notes := 0
	analyticsNote = func(string, string) {
		notes++
		if analytics.NoticeShown(dir) {
			t.Fatal("notice marker written before the notice rendered")
		}
	}
	if err := os.Remove(analytics.NoticePath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	showAnalyticsNotice()
	if notes != 1 || !analytics.NoticeShown(dir) {
		t.Fatalf("notes=%d shown=%v", notes, analytics.NoticeShown(dir))
	}

	// A failed marker write leaves the notice unmarked and retries next time.
	if err := os.Remove(analytics.NoticePath(dir)); err != nil {
		t.Fatal(err)
	}
	markAnalyticsNotice = func(string) error { return errors.New("disk full") }
	showAnalyticsNotice()
	showAnalyticsNotice()
	if notes != 3 {
		t.Fatalf("notes after failed marker writes = %d, want 3", notes)
	}
	if analytics.NoticeShown(dir) {
		t.Fatal("failed marker write appeared as shown")
	}
}
