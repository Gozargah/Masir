//go:build !windows

package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
)

// openLog opens path as launchd and the shell do for a daemon's output.
func openLog(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestTidyOutputLog(t *testing.T) {
	me := identity.Identity{Privileged: true, UID: os.Getuid(), GID: os.Getgid()}
	big := bytes.Repeat([]byte("x"), maxOutputLog+1)
	for name, c := range map[string]struct {
		old  []byte
		mode os.FileMode
		cut  bool
	}{
		"an older version's readable log": {[]byte("from 10.0.0.2 accepted example.com\n"), 0o644, true},
		"a log over the limit":            {big, 0o600, true},
		"a small private log":             {[]byte("panic: last run\n"), 0o600, false},
		"a log launchd just made":         {nil, 0o644, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "masird.log")
			if err := os.WriteFile(path, c.old, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, c.mode); err != nil {
				t.Fatal(err)
			}
			f := openLog(t, path)
			cut, err := tidyOutputLog(f, path, me)
			if err != nil || cut != c.cut {
				t.Fatalf("cut = %v, %v; want %v", cut, err, c.cut)
			}
			// The file launchd holds open is the one that shrank, and output goes on in it.
			if _, err := f.WriteString("starting:\n"); err != nil {
				t.Fatal(err)
			}
			want := "starting:\n"
			if !c.cut {
				want = string(c.old) + want
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != want {
				t.Fatalf("log = %.80q, %v; want %q", got, err, want)
			}
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("mode = %v, %v; want 0600", fi.Mode(), err)
			}
		})
	}
}

// /var/log/masird.log is one file for every account's daemon on the machine. A small private
// log passes the other checks, and the chown would hand one person's output to the next.
func TestTidyOutputLogCutsAnotherAccountsLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masird.log")
	if err := os.WriteFile(path, []byte("serving the account before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := openLog(t, path)
	// Only root can give the file away, so the chown fails here; the cut must not depend on it.
	next := identity.Identity{Privileged: true, UID: os.Getuid() + 1, GID: os.Getgid()}
	if cut, _ := tidyOutputLog(f, path, next); !cut {
		t.Fatal("the log of another account was kept")
	}
	if got, err := os.ReadFile(path); err != nil || len(got) != 0 {
		t.Fatalf("log = %q, %v; want it empty", got, err)
	}
}

// Output the person sent to a file of their own, or through a link, is not masir's to cut.
func TestTidyOutputLogLeavesOtherFilesAlone(t *testing.T) {
	dir := t.TempDir()
	other, path := filepath.Join(dir, "mine.txt"), filepath.Join(dir, "masird.log")
	if err := os.WriteFile(other, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		if cut, err := tidyOutputLog(openLog(t, other), path, identity.Identity{}); cut || err != nil {
			t.Fatalf("%s: cut = %v, %v", when, cut, err)
		}
		got, _ := os.ReadFile(other)
		if fi, err := os.Stat(other); err != nil || fi.Mode().Perm() != 0o644 || string(got) != "keep\n" {
			t.Fatalf("%s: changed to %v %q, %v", when, fi.Mode(), got, err)
		}
	}
	check("no log")
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	check("a link in the log's place")
}
