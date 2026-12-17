package update

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishWindowsReplacementRestoresOldOnFinalRenameFailure(t *testing.T) {
	files := map[string]string{
		"masir.exe":     "old",
		"masir.exe.new": "new",
	}
	rename := func(from, to string) error {
		if from == "masir.exe.new" && to == "masir.exe" {
			return errors.New("sharing violation")
		}
		body, ok := files[from]
		if !ok {
			return os.ErrNotExist
		}
		files[to] = body
		delete(files, from)
		return nil
	}
	remove := func(path string) error {
		if _, ok := files[path]; !ok {
			return os.ErrNotExist
		}
		delete(files, path)
		return nil
	}
	applied := false
	err := publishWindowsReplacement("masir.exe.new", "masir.exe", rename, remove, func(string) { applied = true })
	if err == nil {
		t.Fatal("failed replacement returned nil")
	}
	if files["masir.exe"] != "old" {
		t.Fatalf("live binary = %q, want restored old binary", files["masir.exe"])
	}
	if files["masir.exe.old"] != "" {
		t.Fatal("old copy left at .old after restore")
	}
	if applied {
		t.Fatal("icon applied to a failed replacement")
	}
}

func TestPublishWindowsReplacementReportsRestoreFailure(t *testing.T) {
	restoreErr := errors.New("cannot restore")
	rename := func(from, to string) error {
		switch {
		case from == "masir.exe" && to == "masir.exe.old":
			return nil
		case from == "masir.exe.new":
			return errors.New("sharing violation")
		case from == "masir.exe.old" && to == "masir.exe":
			return restoreErr
		default:
			return os.ErrNotExist
		}
	}
	err := publishWindowsReplacement("masir.exe.new", "masir.exe", rename, func(string) error { return os.ErrNotExist }, func(string) {})
	if !errors.Is(err, restoreErr) || !strings.Contains(err.Error(), "restore") {
		t.Fatalf("err = %v, want both replacement and restore failures", err)
	}
}

func TestPublishWindowsReplacementReportsRemoveError(t *testing.T) {
	removeErr := errors.New("access denied")
	renamed := false
	err := publishWindowsReplacement("masir.exe.new", "masir.exe", func(string, string) error {
		renamed = true
		return nil
	}, func(string) error { return removeErr }, func(string) {})
	if !errors.Is(err, removeErr) {
		t.Fatalf("err = %v, want remove error", err)
	}
	if renamed {
		t.Fatal("binary was moved despite failing to clear stale .old")
	}
}

func TestPublishWindowsReplacementSuccess(t *testing.T) {
	files := map[string]string{
		"masir.exe":     "old",
		"masir.exe.new": "new",
	}
	rename := func(from, to string) error {
		body, ok := files[from]
		if !ok {
			return os.ErrNotExist
		}
		files[to] = body
		delete(files, from)
		return nil
	}
	remove := func(path string) error {
		if _, ok := files[path]; !ok {
			return os.ErrNotExist
		}
		delete(files, path)
		return nil
	}
	applied := ""
	if err := publishWindowsReplacement("masir.exe.new", "masir.exe", rename, remove, func(path string) { applied = path }); err != nil {
		t.Fatal(err)
	}
	if files["masir.exe"] != "new" || applied != "masir.exe" {
		t.Fatalf("live=%q applied=%q", files["masir.exe"], applied)
	}
}

func TestPublishReplacementKeepsRollbackWhenAlreadyInstalled(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "masir")
	tmp := dst + ".new"
	if err := os.WriteFile(dst, []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst+".previous", []byte("old binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishReplacement(tmp, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst + ".previous"); string(got) != "old binary" {
		t.Fatalf("rollback copy = %q, want old binary preserved", got)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temporary replacement still exists: %v", err)
	}
}
