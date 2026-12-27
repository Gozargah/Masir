package subs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode"
)

const hostileName = "fast \x1b[31mred\x1b[0m\x1b]0;owned\x07\nserver"

func TestCleanTextKeepsRealNames(t *testing.T) {
	for _, name := range []string{"🇩🇪 آلمان - سرور یک", "نام‌های فارسی", "👨‍👩‍👧 family", "日本 東京", "plain"} {
		if got := CleanText(name); got != name {
			t.Errorf("CleanText(%q) = %q", name, got)
		}
	}
	if got := CleanText(hostileName + "\xff\u009b1m "); strings.ContainsFunc(got, unicode.IsControl) || !strings.HasPrefix(got, "fast") {
		t.Errorf("CleanText left control characters: %q", got)
	}
	if got := CleanText("two\u2028lines\u2029more"); got != "two lines more" {
		t.Errorf("CleanText left a line break: %q", got)
	}
	// A server without a name is called by its address, which the provider chooses too.
	if got := fallbackName(Config{Protocol: "socks", Address: "host\x1b[31m", Port: 1080}); strings.ContainsFunc(got, unicode.IsControl) {
		t.Errorf("fallbackName left control characters: %q", got)
	}
}

func TestNamesFromAProviderHoldNoControlCharacters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte(hostileName)))
		w.Write([]byte("trojan://secret@example.com:443?security=tls&sni=example.com#" + url.PathEscape(hostileName)))
	}))
	defer srv.Close()
	m := newTestManager(t, nil)
	s, err := m.Add(context.Background(), srv.URL, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(what, name string) {
		t.Helper()
		if strings.ContainsFunc(name, unicode.IsControl) || !strings.HasPrefix(name, "fast") {
			t.Errorf("%s: %q", what, name)
		}
	}
	check("title", s.Name)
	check("server", s.Configs[0].Name)

	// An older masir saved names as they came.
	raw, err := os.ReadFile(m.path(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	saved["name"] = hostileName
	saved["configs"].([]any)[0].(map[string]any)["name"] = hostileName
	if raw, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.path(s.ID), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err = m.Get(s.ID); err != nil {
		t.Fatal(err)
	}
	check("saved title", s.Name)
	check("saved server", s.Configs[0].Name)
}
