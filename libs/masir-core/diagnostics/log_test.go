package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestRedactEscapedQuoteInCredential(t *testing.T) {
	raw := `Get "https://example.invalid/sub?token=abc\"privateTail": connection refused`
	got := Redact(raw)
	if strings.Contains(got, "privateTail") || strings.Contains(got, "abc") || strings.Contains(got, "example.invalid") {
		t.Fatal(got)
	}
	if !strings.Contains(got, ": connection refused") {
		t.Fatal(got)
	}
}

func TestAppendBoundsOversizedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masir-cli.log")
	entry := Entry{
		Time:      time.Now(),
		Level:     "error",
		Component: "cli",
		Action:    "Import subscription",
		Detail:    strings.Repeat("retry failed ", maxRecordBytes/8) + " final cause",
	}
	if err := Append(path, entry); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxRecordBytes+1 {
		t.Fatalf("recorded line is %d bytes", info.Size())
	}
	rows, err := Recent(path, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if !strings.Contains(rows[0].Detail, "…[truncated]") {
		t.Fatalf("missing truncation marker: %q", rows[0].Detail[len(rows[0].Detail)-40:])
	}
}
