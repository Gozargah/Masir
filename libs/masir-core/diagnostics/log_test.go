package diagnostics

import (
	"strings"
	"testing"
)

func TestRedactJoinedFailures(t *testing.T) {
	raw := strings.Repeat("network timeout ", 40) + "\nGet https://provider.example/sub/secret: dial tcp 10.1.2.3\nAuthorization: Bearer private\nvia proxy: password=private connection refused"
	got := Redact(raw)
	for _, leak := range []string{"private", "provider.example", "10.1.2.3", "secret"} {
		if strings.Contains(got, leak) {
			t.Fatal(got)
		}
	}
	if !strings.Contains(got, "via proxy:") || !strings.HasSuffix(got, "connection refused") {
		t.Fatal(got)
	}
}
