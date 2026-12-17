//go:build !windows

package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
)

func desktopStagingTestAllowed() bool { return true }

// A privileged daemon must never stage under the served user's writable config
// directory. The platform staging directory is injected here so the selection logic
// is testable on every non-Windows host.
func TestPrivilegedUpdateStagingIgnoresUserConfigDirectory(t *testing.T) {
	s := newTestServer(t)
	s.id = identity.Identity{Privileged: true, UID: 501}
	configDir := t.TempDir()
	protected := filepath.Join(t.TempDir(), "protected", "masir")
	old := makePrivilegedUpdateDir
	t.Cleanup(func() { makePrivilegedUpdateDir = old })
	calledUID, calledTarget := 0, ""
	makePrivilegedUpdateDir = func(uid int, target string) (string, error) {
		calledUID, calledTarget = uid, target
		if err := os.MkdirAll(filepath.Join(protected, ".."), 0o700); err != nil {
			return "", err
		}
		return protected, nil
	}
	if got := s.updateDir(configDir, "masir"); got != protected {
		t.Fatalf("privileged staging = %q, want %q", got, protected)
	}
	if calledUID != 501 || calledTarget != "masir" {
		t.Fatalf("platform staging called with uid=%d target=%q", calledUID, calledTarget)
	}
	if strings.HasPrefix(protected, configDir) {
		t.Fatal("test fixture would be inside the user config")
	}

	failure := errors.New("no protected staging")
	makePrivilegedUpdateDir = func(int, string) (string, error) { return "", failure }
	if got := s.updateDir(configDir, "geo"); got != "" {
		t.Fatalf("failed protected staging fell back to %q", got)
	}

	s.id.Privileged = false
	want := filepath.Join(configDir, "updates", "user", "geo")
	if got := s.updateDir(configDir, "geo"); got != want {
		t.Fatalf("user staging = %q, want %q", got, want)
	}
}
