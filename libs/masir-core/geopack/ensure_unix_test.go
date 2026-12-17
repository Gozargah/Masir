//go:build !windows

package geopack

import (
	"os"
	"path/filepath"
	"testing"
)

// canonicalTempDir avoids host-level symlinks such as macOS's /var -> /private/var
// so the component walk starts from a real path, like a production install path.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestEnsureInstalledDirectoryCreatesAndValidates(t *testing.T) {
	base := canonicalTempDir(t)
	dir := filepath.Join(base, "service", "nested")
	if err := EnsureInstalledDirectory(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("created %v, %v; want directory mode 0755", fi, err)
	}
	if err := EnsureInstalledDirectory(dir); err != nil {
		t.Fatalf("existing directory: %v", err)
	}
}

func TestEnsureInstalledDirectoryRefusesSymlinksAndWritableDirs(t *testing.T) {
	base := canonicalTempDir(t)
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "masir-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstalledDirectory(link); err == nil {
		t.Fatal("accepted a symlink service directory")
	}

	// A symlink in an ancestor must not be followed while creating the service dir.
	realParent := filepath.Join(base, "real-parent")
	if err := os.Mkdir(realParent, 0o755); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(base, "link-parent")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstalledDirectory(filepath.Join(linkParent, "service")); err == nil {
		t.Fatal("accepted a symlink ancestor")
	}
	if _, err := os.Lstat(filepath.Join(realParent, "service")); !os.IsNotExist(err) {
		t.Fatalf("created through symlink ancestor: %v", err)
	}

	for _, mode := range []os.FileMode{0o775, 0o777} {
		writable := filepath.Join(base, "writable-"+mode.String())
		if err := os.Mkdir(writable, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(writable, mode); err != nil {
			t.Fatal(err)
		}
		if err := EnsureInstalledDirectory(writable); err == nil {
			t.Fatalf("accepted mode-%o service directory", mode)
		}
	}

	writableParent := filepath.Join(base, "writable-parent")
	if err := os.Mkdir(writableParent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(writableParent, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstalledDirectory(filepath.Join(writableParent, "service")); err == nil {
		t.Fatal("accepted a group-writable ancestor")
	}

	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstalledDirectory(file); err == nil {
		t.Fatal("accepted a regular file as service directory")
	}
	if err := EnsureInstalledDirectory(filepath.Join(file, "service")); err == nil {
		t.Fatal("accepted a regular file as a path component")
	}

	if os.Geteuid() == 0 {
		foreign := filepath.Join(base, "foreign-owner")
		if err := os.Mkdir(foreign, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(foreign, 12345, 12345); err != nil {
			t.Fatal(err)
		}
		if err := EnsureInstalledDirectory(foreign); err == nil {
			t.Fatal("accepted a directory owned by another uid")
		}
	}
}

func openFDCount() (int, bool) {
	for _, dir := range []string{"/dev/fd", "/proc/self/fd"} {
		entries, err := os.ReadDir(dir)
		if err == nil {
			return len(entries), true
		}
	}
	return 0, false
}

func TestEnsureInstalledDirectoryClosesDescriptors(t *testing.T) {
	base := canonicalTempDir(t)
	dir := filepath.Join(base, "fd-check", "nested")
	link := filepath.Join(base, "fd-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	before, ok := openFDCount()
	if !ok {
		t.Skip("no descriptor directory available")
	}
	for i := 0; i < 16; i++ {
		if err := EnsureInstalledDirectory(dir); err != nil {
			t.Fatalf("success path: %v", err)
		}
	}
	if after, _ := openFDCount(); after != before {
		t.Fatalf("success leaked descriptors: before=%d after=%d", before, after)
	}
	beforeErr, _ := openFDCount()
	for i := 0; i < 16; i++ {
		if err := EnsureInstalledDirectory(link); err == nil {
			t.Fatal("accepted symlink service directory")
		}
	}
	if after, _ := openFDCount(); after != beforeErr {
		t.Fatalf("error path leaked descriptors: before=%d after=%d", beforeErr, after)
	}
}

func TestEnsureInstalledDirectoryDoesNotDoubleClose(t *testing.T) {
	base := canonicalTempDir(t)
	dir := filepath.Join(base, "double-close", "nested", "leaf")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(base, "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	errs := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			f, err := os.Open(probe)
			if err != nil {
				select {
				case errs <- err:
				default:
				}
				return
			}
			if _, err := f.Stat(); err != nil {
				select {
				case errs <- err:
				default:
				}
				_ = f.Close()
				return
			}
			_ = f.Close()
		}
	}()
	for i := 0; i < 200; i++ {
		if err := EnsureInstalledDirectory(dir); err != nil {
			close(stop)
			t.Fatalf("EnsureInstalledDirectory: %v", err)
		}
	}
	close(stop)
	select {
	case err := <-errs:
		t.Fatalf("concurrent descriptor closed by EnsureInstalledDirectory: %v", err)
	default:
	}
}
