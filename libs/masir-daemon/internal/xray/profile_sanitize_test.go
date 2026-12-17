package xray

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestProfileSanitizesUnsafeGlobalFields(t *testing.T) {
	const key = "MASIR_TEST_PROFILE_ENV_SHOULD_NOT_APPLY"
	_ = os.Unsetenv(key)
	defer os.Unsetenv(key)

	p, err := ParseProfile([]byte(`{
		"env":{"` + key + `":"injected"},
		"geodata":{"cron":"@daily","assets":[{"url":"https://example.com/geoip.dat","file":"geoip.dat"}]},
		"log":{"loglevel":"warning","access":"/tmp/masir-test-access.log","error":"/tmp/masir-test-error.log"},
		"outbounds":[{"tag":"direct","protocol":"freedom"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"env"`, `"geodata"`, "/tmp/masir-test-access.log", "/tmp/masir-test-error.log"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("bootstrap kept %s: %s", forbidden, raw)
		}
	}
	c := New("")
	defer c.Close()
	if err := c.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(key); got != "" {
		t.Fatalf("profile env was applied to the daemon process: %q", got)
	}
}

func TestProfileKeepsManagedErrorLog(t *testing.T) {
	path := "/var/run/masir/501/xray-error.log"
	p, err := ParseProfile([]byte(`{"log":{"loglevel":"warning","error":"`+path+`"},"outbounds":[{"tag":"direct","protocol":"freedom"}]}`), path)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(mustBootstrap(t, p), &top); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(top["log"]), path) {
		t.Fatalf("managed error log lost: %s", top["log"])
	}
}

func TestProfileRejectsArbitraryErrorLogPath(t *testing.T) {
	const bad = "/etc/attacker/xray-error.log"
	p, err := ParseProfile([]byte(`{"log":{"loglevel":"warning","error":"` + bad + `"},"outbounds":[{"tag":"direct","protocol":"freedom"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mustBootstrap(t, p)), bad) {
		t.Fatalf("arbitrary error log path survived sanitization: %s", mustBootstrap(t, p))
	}
	// An explicit daemon-managed path is still accepted.
	const managed = "/tmp/masir-test/xray-error.log"
	p, err = ParseProfile([]byte(`{"log":{"loglevel":"warning","error":"`+managed+`"},"outbounds":[{"tag":"direct","protocol":"freedom"}]}`), managed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mustBootstrap(t, p)), managed) {
		t.Fatalf("explicit managed error log lost: %s", mustBootstrap(t, p))
	}
}

func mustBootstrap(t *testing.T, p *Profile) []byte {
	t.Helper()
	raw, err := p.bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
