package analytics

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestPropertyContractRejectsPrivateAndReservedPayloads(t *testing.T) {
	id := EventID()
	got := Properties(map[string]any{"$set": map[string]any{"email": "private@example.com"}, "raw_url": "https://secret.example.com", "error_message": "read /Users/private/settings.json: failed", "operation_id": id, "source": "gui", "state": map[string]any{"secret": "value"}})
	if len(got) != 3 || got["operation_id"] != id || got["source"] != "gui" || got["error_message"] != "read <path>: failed" {
		t.Fatalf("properties=%v", got)
	}
}
func TestOfflineConsent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")
	if Allowed(dir, "0.1.3") {
		t.Fatal("missing notice allowed telemetry")
	}
	_ = MarkNoticeShown(dir)
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":false}`), 0600)
	t.Setenv("MASIR_ANALYTICS", "on")
	if Allowed(dir, "0.1.3") {
		t.Fatal("environment bypassed opt-out")
	}
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":true}`), 0600)
	if !Allowed(dir, "0.1.3") {
		t.Fatal("consent not honored")
	}
	t.Setenv("DO_NOT_TRACK", "1")
	if Allowed(dir, "0.1.3") {
		t.Fatal("DNT ignored")
	}
}
func TestOfflineConsentMissingSettingsDefaultsAfterNotice(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")
	if err := MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	if !Allowed(dir, "0.1.3") {
		t.Fatal("notice-only install was denied the default setting")
	}
	if AllowedStrict(dir, "0.1.3") {
		t.Fatal("strict offline gate allowed a missing settings file")
	}
	if ConsentAllowedStrict(dir, "0.1.3") {
		t.Fatal("strict consent gate allowed a missing settings file")
	}
	if !ConsentAllowed(dir, "0.1.3") {
		t.Fatal("notice display gate denied fresh install")
	}
}
func TestOfflineConsentMalformedSettingsFailClosed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")
	if err := MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{invalid`,
		`null`,
		`[]`,
		`{"analytics":"yes"}`,
		`{"analytics":null}`,
		`{"analytics":1}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if Allowed(dir, "0.1.3") || AllowedStrict(dir, "0.1.3") {
			t.Errorf("malformed settings %q allowed telemetry", raw)
		}
	}
}

func TestAllowedWithReaderTreatsReadErrorsAndMissingAsDistinct(t *testing.T) {
	dir := "cfg"
	read := func(path string) ([]byte, error) {
		switch filepath.Base(path) {
		case "notice":
			return []byte("shown\n"), nil
		case "settings.json":
			return nil, fs.ErrPermission
		}
		return nil, fs.ErrNotExist
	}
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")
	if AllowedWith(read, dir, "0.1.3") {
		t.Fatal("unreadable settings allowed telemetry")
	}
	missing := func(path string) ([]byte, error) {
		if filepath.Base(path) == "notice" {
			return []byte("shown\n"), nil
		}
		return nil, fs.ErrNotExist
	}
	if !AllowedWith(missing, dir, "0.1.3") {
		t.Fatal("missing default-enabled settings denied telemetry")
	}
	if AllowedStrictWith(missing, dir, "0.1.3") {
		t.Fatal("strict gate allowed missing settings")
	}
}

func TestNoticeShownRejectsEmptyAndDirectories(t *testing.T) {
	dir := t.TempDir()
	marker := NoticePath(dir)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if NoticeShown(dir) {
		t.Fatal("missing marker counted as shown")
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if NoticeShown(dir) {
		t.Fatal("empty marker counted as shown")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if NoticeShown(dir) {
		t.Fatal("directory marker counted as shown")
	}
	_ = os.Remove(marker)
	if err := MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	if !NoticeShown(dir) {
		t.Fatal("marked notice not seen")
	}
}

func TestAllowedStrictRequiresNoticeAndSetting(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("MASIR_ANALYTICS", "")
	if err := MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !AllowedStrict(dir, "0.1.3") {
		t.Fatal("valid strict consent denied")
	}
	t.Setenv("MASIR_ANALYTICS", "off")
	if AllowedStrict(dir, "0.1.3") {
		t.Fatal("environment opt-out ignored")
	}
	t.Setenv("MASIR_ANALYTICS", "")
	t.Setenv("DO_NOT_TRACK", "1")
	if AllowedStrict(dir, "0.1.3") {
		t.Fatal("DO_NOT_TRACK ignored")
	}
}

func TestContractKeepsExistingBoundedRuleMetadataAfterJSONReplay(t *testing.T) {
	p := Properties(map[string]any{"matchers": []any{"domain", "process"}, "prepend": true, "renamed": false, "url_changed": true})
	matchers, ok := p["matchers"].([]string)
	if !ok || len(matchers) != 2 || p["prepend"] != true || p["url_changed"] != true {
		t.Fatalf("lost existing metadata: %v", p)
	}
}
