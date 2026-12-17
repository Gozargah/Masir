//go:build !windows

package diagnostics

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiagnosticSymlinksAreRefused(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := Entry{Time: time.Now(), Level: "error", Component: "cli", Action: "append", Detail: "failure"}
	unchanged := func() {
		t.Helper()
		data, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "original" {
			t.Fatalf("victim changed to %q", data)
		}
	}

	logPath := filepath.Join(dir, "masir-cli.log")
	if err := os.Symlink(victim, logPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := Append(logPath, entry); err == nil {
		t.Fatal("Append followed a symlink log path")
	}
	unchanged()
	if _, err := Recent(logPath, 10); err == nil {
		t.Fatal("Recent followed a symlink log path")
	}
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(victim, logPath+".lock"); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := Append(logPath, entry); err == nil {
		t.Fatal("Append followed a symlink lock path")
	}
	unchanged()
}
