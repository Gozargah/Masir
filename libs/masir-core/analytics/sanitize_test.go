package analytics

import (
	"strings"
	"testing"
)

func TestSanitizeMessage(t *testing.T) {
	in := `failed https://example.com/path?token=abc at 1.2.3.4 /Users/me/config.json ` +
		`for user@example.com id 123e4567-e89b-12d3-a456-426614174000 token ` + strings.Repeat("a", 40)
	got := SanitizeMessage(in)
	for _, leak := range []string{"example.com", "1.2.3.4", "/Users/me", "user@example.com", "123e4567", strings.Repeat("a", 40)} {
		if strings.Contains(got, leak) {
			t.Errorf("SanitizeMessage leaked %q: %q", leak, got)
		}
	}
	if !strings.Contains(got, "<url>") || !strings.Contains(got, "<ip>") {
		t.Errorf("SanitizeMessage = %q", got)
	}
	if len(got) > 201 {
		t.Errorf("message too long: %d", len(got))
	}
}

// Rule, config and subscription names are the user's own words; Go wraps them in quotes.
func TestSanitizeMessageHidesQuotedNames(t *testing.T) {
	got := SanitizeMessage(`rule "my-bank-vpn": invalid port; config ` + "`Frankfurt 2`" + ` not found`)
	for _, leak := range []string{"bank", "Frankfurt"} {
		if strings.Contains(got, leak) {
			t.Errorf("SanitizeMessage leaked %q: %q", leak, got)
		}
	}
	if !strings.Contains(got, "invalid port") {
		t.Errorf("SanitizeMessage dropped the useful part: %q", got)
	}
}

func TestSanitizeMessagePrivacyCases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		leak []string
		keep string
	}{
		{
			name: "escaped quotes",
			in:   `Get "https://example.invalid/sub?token=abc\"privateTail": connection refused`,
			leak: []string{"example.invalid", "privateTail", "token=abc"},
			keep: "connection refused",
		},
		{
			name: "single quoted name",
			in:   `rule 'alice-bank': invalid port`,
			leak: []string{"alice-bank"},
			keep: "invalid port",
		},
		{
			name: "bracketed ipv6",
			in:   `listen tcp [::1]:7890: bind: address already in use`,
			leak: []string{"[::1]", "::1"},
			keep: "address already in use",
		},
		{
			name: "compressed ipv6",
			in:   `connect to fd00::1:443 failed`,
			leak: []string{"fd00::1", "fd00"},
			keep: "failed",
		},
		{
			name: "zoned ipv6",
			in:   `connect to fe80::1%eth0 failed`,
			leak: []string{"fe80::1", "fe80", "eth0"},
			keep: "failed",
		},
		{
			name: "zoned ipv6 wlan0",
			in:   `route to fe80::1%wlan0 unreachable`,
			leak: []string{"fe80::1", "fe80", "wlan0", "%wlan0"},
			keep: "unreachable",
		},
		{
			name: "bracketed zoned ipv6",
			in:   `listen tcp [fe80::1%wlan0]:443: bind: address already in use`,
			leak: []string{"fe80::1", "fe80", "wlan0", "[fe80", "%wlan0"},
			keep: "address already in use",
		},
		{
			name: "bracketed zoned ipv6 eth0",
			in:   `dial [fe80::1%eth0]:443 failed`,
			leak: []string{"fe80::1", "fe80", "eth0", "[fe80"},
			keep: "failed",
		},
		{
			name: "single segment path",
			in:   `open /secret: permission denied`,
			leak: []string{"/secret"},
			keep: "permission denied",
		},
		{
			name: "unix path with spaces",
			in:   `open /Users/alice/My Private Folder/settings.json: denied`,
			leak: []string{"Private Folder", "/Users/alice"},
			keep: "denied",
		},
		{
			name: "windows path with spaces",
			in:   `open C:\Users\Alice\My Private Folder\settings.json: denied`,
			leak: []string{"Private Folder", `C:\Users`, "Alice"},
			keep: "denied",
		},
		{
			name: "unc windows path",
			in:   `open \\fileserver\share\Users\Alice\secret.txt: denied`,
			leak: []string{"fileserver", "share", "Users", "Alice", "secret.txt"},
			keep: "denied",
		},
		{
			name: "extended windows path",
			in:   `open \\?\C:\Users\Alice\My Private Folder\settings.json: denied`,
			leak: []string{`C:\Users`, "Users", "Alice", "Private Folder", "settings.json"},
			keep: "denied",
		},
		{
			name: "non-http url query",
			in:   `dial ws://secret.example.com/path?token=abc failed`,
			leak: []string{"secret.example.com", "token=abc", "/path"},
			keep: "failed",
		},
		{
			name: "vless credentials url",
			in:   `dial vless://uuid-secret@secret.example.com:443?security=tls failed`,
			leak: []string{"uuid-secret", "secret.example.com", "security=tls"},
			keep: "failed",
		},
		{
			name: "password in text",
			in:   `shadowsocks password hunter2 leaked`,
			leak: []string{"hunter2"},
			keep: "leaked",
		},
		{
			name: "authorization bearer",
			in:   `request failed Authorization: Bearer private`,
			leak: []string{"private"},
			keep: "request failed",
		},
		{
			name: "underscore db password",
			in:   `DB_PASSWORD=hunter2`,
			leak: []string{"hunter2"},
			keep: "DB_PASSWORD=<redacted>",
		},
		{
			name: "underscore api key",
			in:   `MY_API_KEY=secretvalue`,
			leak: []string{"secretvalue"},
			keep: "MY_API_KEY=<redacted>",
		},
		{
			name: "underscore access token",
			in:   `ACCESS_TOKEN=abc123secret`,
			leak: []string{"abc123secret"},
			keep: "ACCESS_TOKEN=<redacted>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeMessage(tc.in)
			for _, leak := range tc.leak {
				if strings.Contains(got, leak) {
					t.Errorf("SanitizeMessage(%q) leaked %q: %q", tc.in, leak, got)
				}
			}
			if !strings.Contains(got, tc.keep) {
				t.Errorf("SanitizeMessage(%q) lost useful %q: %q", tc.in, tc.keep, got)
			}
		})
	}
}

func TestSanitizeMessageKeepsOrdinaryWording(t *testing.T) {
	for _, in := range []string{
		`permission denied`,
		`invalid token in request`,
		`shadowsocks password is missing`,
		`Get "https://provider.example/sub?token=abc\"privateTail": connection refused`,
	} {
		got := SanitizeMessage(in)
		if strings.HasPrefix(got, "<") && !strings.Contains(got, " ") {
			t.Errorf("SanitizeMessage(%q) swallowed all wording: %q", in, got)
		}
	}
	got := SanitizeMessage(`invalid token in request`)
	if !strings.Contains(got, "invalid token in request") {
		t.Errorf("over-redacted ordinary wording: %q", got)
	}
	props := Properties(map[string]any{"error_message": `Get "https://example.invalid/sub?token=abc\"privateTail": connection refused`})
	msg, _ := props["error_message"].(string)
	if strings.Contains(msg, "privateTail") || strings.Contains(msg, "example.invalid") {
		t.Errorf("Properties leaked escaped quote tail: %q", msg)
	}
}

func TestFingerprintGroupsSameErrorsDespiteDifferentNames(t *testing.T) {
	a := Fingerprint(`rule "one": invalid port`)
	b := Fingerprint(`rule "two": invalid port`)
	if a != b {
		t.Errorf("fingerprints differ: %s vs %s", a, b)
	}
}
