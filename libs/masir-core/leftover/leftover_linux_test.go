package leftover

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const tunnelRules = "0:\tfrom all lookup local\n32765:\tnot from all fwmark 0x2000/0x2000 lookup 7353\n32766:\tfrom all lookup main\n"

// killed is a machine where a daemon was killed while its tunnel was up.
func killed(t *testing.T) {
	t.Helper()
	oldRun, oldProc, oldRules, oldRedirected, oldRuns := runDir, proc, ipRules, redirected, serviceRuns
	t.Cleanup(func() {
		runDir, proc, ipRules, redirected, serviceRuns = oldRun, oldProc, oldRules, oldRedirected, oldRuns
	})
	serviceRuns = func(context.Context) bool { return false }
	runDir, proc = t.TempDir(), t.TempDir()
	ipRules = func(context.Context, string) string { return tunnelRules }
	redirected = func(context.Context) bool { return true }
	write(t, filepath.Join(runDir, DNSNote), "")
	write(t, filepath.Join(runDir, "dns.lock"), "")
	write(t, filepath.Join(proc, "locks"), "1: POSIX  ADVISORY  WRITE 1 00:19:1 0 EOF\n")
	write(t, filepath.Join(proc, "net/udp"), "  sl  local_address rem_address\n   1: 3500007F:0035 00000000:0000 07\n"+
		// systemd-resolved, still waiting for the daemon that was killed
		"   2: 0100007F:B0C4 0202007F:0035 01\n")
}

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func look() Found { return Look(context.Background()) }

func TestWhatAKilledDaemonLeftIsFound(t *testing.T) {
	killed(t)
	if got := look(); got != (Found{DNS: true, Routes: true}) || !strings.Contains(got.Problem(), "names don't resolve") {
		t.Fatalf("found %+v: %s", got, got.Problem())
	}
	// The firewall was reloaded since, which drops the table. The note stays.
	redirected = func(context.Context) bool { return false }
	if got := look(); got != (Found{Routes: true}) || strings.Contains(got.Problem(), "resolve") {
		t.Errorf("without the table: %+v: %s", got, got.Problem())
	}
	ipRules = func(context.Context, string) string { return "32766:\tfrom all lookup main\n" }
	if got := look(); got.Any() {
		t.Errorf("nothing was left, found %+v", got)
	}
	ipRules = func(context.Context, string) string {
		return "100:\tfrom 192.0.2.7 lookup 73530\n32766:\tfrom all lookup main\n"
	}
	if got := look(); got.Any() {
		t.Errorf("another program's table was taken for Masir's: %+v", got)
	}
}

// Another firewall that refuses lookups isn't Masir's.
func TestNothingIsClaimedWithoutTheNote(t *testing.T) {
	killed(t)
	ipRules = func(context.Context, string) string { return "" }
	if err := os.Remove(filepath.Join(runDir, DNSNote)); err != nil {
		t.Fatal(err)
	}
	if got := look(); got.Any() {
		t.Errorf("found %+v", got)
	}
}

// The locks are real ones, so that this knows how the kernel prints them.
func TestWhatADaemonOrAnUpdateUsesIsNotLeft(t *testing.T) {
	for _, name := range []string{"dns.lock", "hold.lock"} {
		t.Run(name, func(t *testing.T) {
			killed(t)
			locks := filepath.Join(proc, "locks")
			if err := errors.Join(os.Remove(locks), os.Symlink("/proc/locks", locks)); err != nil {
				t.Fatal(err)
			}
			fd, err := unix.Open(filepath.Join(runDir, name), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			if got := look(); got.Any() || InUse(context.Background()) == nil {
				t.Errorf("found %+v", got)
			}
			// Whoever cleans up has the DNS lock itself.
			if err := InUseBesidesLock(context.Background()); (err != nil) != (name == "hold.lock") {
				t.Errorf("besides the lock: %v", err)
			}
			unix.Close(fd)
			if got := look(); !got.Any() {
				t.Error("still in use after the process let go")
			}
		})
	}
	t.Run("an older daemon's resolver", func(t *testing.T) {
		killed(t)
		write(t, filepath.Join(proc, "net/udp"), "   1: 0202007F:0035 00000000:0000 07\n")
		if got := look(); got.Any() {
			t.Errorf("found %+v", got)
		}
	})
	t.Run("a service between a crash and its restart", func(t *testing.T) {
		killed(t)
		serviceRuns = func(context.Context) bool { return true }
		if got := look(); got.Any() || InUseBesidesLock(context.Background()) == nil {
			t.Errorf("found %+v", got)
		}
	})
	t.Run("the locks can't be read", func(t *testing.T) {
		killed(t)
		if err := os.Remove(filepath.Join(proc, "locks")); err != nil {
			t.Fatal(err)
		}
		if got := look(); got.Any() {
			t.Errorf("found %+v", got)
		}
	})
}
