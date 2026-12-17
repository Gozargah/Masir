//go:build windows

package wintun

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureRefusesUserWritableDirectory(t *testing.T) {
	dir := t.TempDir()
	err := ensureWith(dir, []byte("v1"), windowsOps())
	if err == nil {
		t.Fatal("expected a user-writable directory to be refused")
	}
	if _, statErr := os.Stat(filepath.Join(dir, Name)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("DLL was written into a user-writable directory: %v", statErr)
	}
}
