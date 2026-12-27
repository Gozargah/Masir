package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestInstallRootsProtectLinuxAndMacPaths(t *testing.T) {
	old := ensureRootDir
	t.Cleanup(func() { ensureRootDir = old })
	var got []string
	ensureRootDir = func(dir string, owner int, mode os.FileMode) error {
		got = append(got, fmt.Sprintf("%s:%d:%#o", dir, owner, mode))
		return nil
	}
	if err := ensureInstallRoots("linux", "/usr/local/lib/masir"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"/usr/local/lib:0:0755", "/usr/local/lib/masir:0:0755"}) {
		t.Fatalf("linux roots = %v", got)
	}
	got = nil
	if err := ensureInstallRoots("darwin", "/Library/PrivilegedHelperTools/masir"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"/Library:0:0755", "/Library/PrivilegedHelperTools:0:0755", "/Library/PrivilegedHelperTools/masir:0:0755"}) {
		t.Fatalf("darwin roots = %v", got)
	}
	got = nil
	wantErr := errors.New("unsafe root")
	ensureRootDir = func(dir string, _ int, _ os.FileMode) error {
		got = append(got, dir)
		if len(got) == 2 {
			return wantErr
		}
		return nil
	}
	if err := ensureInstallRoots("linux", "/usr/local/lib/masir"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if !slices.Equal(got, []string{"/usr/local/lib", "/usr/local/lib/masir"}) {
		t.Fatalf("roots visited = %v", got)
	}
}

func writeRollbackFixture(t *testing.T) (dir, bin string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "Masir")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(bin+".previous", "old bin")
	write(bin, "new bin")
	write(filepath.Join(dir, "geoip.dat.previous"), "old ip")
	write(filepath.Join(dir, "geosite.dat.previous"), "old site")
	write(filepath.Join(dir, "geoip.dat"), "new ip")
	write(filepath.Join(dir, "geosite.dat"), "new site")
	return dir, bin
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func assertNoRollbackLeftovers(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.rollback*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("rollback left temporary files: %v", matches)
	}
}

func TestRollbackServiceBinaryStagesAndRestores(t *testing.T) {
	dir, bin := writeRollbackFixture(t)
	ip := filepath.Join(dir, "geoip.dat")
	site := filepath.Join(dir, "geosite.dat")
	meta := filepath.Join(dir, geopack.InstalledName)
	if err := os.WriteFile(meta, []byte("new meta"), 0o600); err != nil {
		t.Fatal(err)
	}
	var order []string
	stop := func() (bool, error) {
		order = append(order, "stop")
		assertContent(t, bin, "new bin")
		assertContent(t, ip, "new ip")
		assertContent(t, site, "new site")
		return true, nil
	}
	restart := func() error {
		order = append(order, "restart")
		return nil
	}
	label := func(path string) error {
		order = append(order, "label")
		if path != bin {
			t.Fatalf("labeled %q, want %q", path, bin)
		}
		return nil
	}
	if err := rollbackServiceBinary(bin, stop, restart, label); err != nil {
		t.Fatalf("rollbackServiceBinary = %v", err)
	}
	if !slices.Equal(order, []string{"stop", "label", "restart"}) {
		t.Fatalf("order = %v", order)
	}
	assertContent(t, bin, "old bin")
	assertContent(t, ip, "old ip")
	assertContent(t, site, "old site")
	if _, err := os.Stat(meta); !os.IsNotExist(err) {
		t.Fatalf("meta should have been removed: %v", err)
	}
	assertNoRollbackLeftovers(t, dir)
}

func TestRollbackServiceBinaryRestoresPreviousMeta(t *testing.T) {
	dir, bin := writeRollbackFixture(t)
	meta := filepath.Join(dir, geopack.InstalledName)
	if err := os.WriteFile(meta, []byte("new meta"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta+".previous", []byte("old meta"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := func() (bool, error) { return false, nil }
	restart := func() error { return nil }
	label := func(string) error { return nil }
	if err := rollbackServiceBinary(bin, stop, restart, label); err != nil {
		t.Fatalf("rollbackServiceBinary = %v", err)
	}
	assertContent(t, meta, "old meta")
	assertNoRollbackLeftovers(t, dir)
}

func TestRollbackServiceBinaryStageFailureLeavesEverythingUntouched(t *testing.T) {
	dir, bin := writeRollbackFixture(t)
	ip := filepath.Join(dir, "geoip.dat")
	site := filepath.Join(dir, "geosite.dat")
	sitePrev := site + ".previous"
	if err := os.Remove(sitePrev); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sitePrev, 0o755); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() (bool, error) { stopped = true; return true, nil }
	restart := func() error { t.Fatal("restarted after a stage failure"); return nil }
	label := func(string) error { t.Fatal("labeled after a stage failure"); return nil }
	if err := rollbackServiceBinary(bin, stop, restart, label); err == nil {
		t.Fatal("rollbackServiceBinary succeeded with an unreadable previous geo file")
	}
	if stopped {
		t.Fatal("stopped the service before staging succeeded")
	}
	assertContent(t, bin, "new bin")
	assertContent(t, ip, "new ip")
	assertContent(t, site, "new site")
	assertNoRollbackLeftovers(t, dir)
}

func TestRollbackServiceBinaryRestoresEverythingOnApplyFailure(t *testing.T) {
	dir, bin := writeRollbackFixture(t)
	ip := filepath.Join(dir, "geoip.dat")
	site := filepath.Join(dir, "geosite.dat")
	oldRename := rollbackRename
	t.Cleanup(func() { rollbackRename = oldRename })
	calls := 0
	rollbackRename = func(from, to string) error {
		calls++
		if calls == 6 {
			return errors.New("simulated rename failure")
		}
		return os.Rename(from, to)
	}
	restarted := 0
	stop := func() (bool, error) { return true, nil }
	restart := func() error { restarted++; return nil }
	label := func(string) error { t.Fatal("labeled after a failed swap"); return nil }
	if err := rollbackServiceBinary(bin, stop, restart, label); err == nil {
		t.Fatal("rollbackServiceBinary succeeded despite the rename failure")
	}
	assertContent(t, bin, "new bin")
	assertContent(t, ip, "new ip")
	assertContent(t, site, "new site")
	if restarted != 1 {
		t.Fatalf("restarted %d times after a failed swap, want 1 so the running service isn't left down", restarted)
	}
	assertNoRollbackLeftovers(t, dir)
}

func TestRollbackServiceBinaryStopFailureLeavesEverythingUntouched(t *testing.T) {
	dir, bin := writeRollbackFixture(t)
	stopErr := errors.New("the service won't stop")
	restart := func() error { t.Fatal("restarted although stop failed"); return nil }
	label := func(string) error { t.Fatal("labeled although stop failed"); return nil }
	err := rollbackServiceBinary(bin, func() (bool, error) { return false, stopErr }, restart, label)
	if !errors.Is(err, stopErr) {
		t.Fatalf("err = %v, want the stop error", err)
	}
	assertContent(t, bin, "new bin")
	assertNoRollbackLeftovers(t, dir)
}

func TestRollbackServiceBinaryRestartsAfterLabelFailureWhenStopped(t *testing.T) {
	_, bin := writeRollbackFixture(t)
	labelErr := errors.New("label failed")
	restarted := 0
	stop := func() (bool, error) { return true, nil }
	restart := func() error { restarted++; return nil }
	label := func(string) error { return labelErr }
	if err := rollbackServiceBinary(bin, stop, restart, label); !errors.Is(err, labelErr) {
		t.Fatalf("err = %v, want %v", err, labelErr)
	}
	if restarted != 1 {
		t.Fatalf("restarted %d times, want 1", restarted)
	}

	_, bin2 := writeRollbackFixture(t)
	restarted = 0
	if err := rollbackServiceBinary(bin2, func() (bool, error) { return false, nil }, restart, label); !errors.Is(err, labelErr) {
		t.Fatalf("err = %v, want %v", err, labelErr)
	}
	if restarted != 0 {
		t.Fatalf("restarted %d times although the service was not stopped", restarted)
	}
}

func TestInstallBinaryRestartsServiceOnLaterFailure(t *testing.T) {
	oldDir, oldPath := serviceInstallDir, serviceBinaryPath
	oldStop, oldRestart := stopServiceForInstallFn, restartServiceFn
	oldRoots, oldLabel := ensureRootDir, labelServiceBinary
	oldEnsureDir := ensureInstalledDirectory
	t.Cleanup(func() {
		serviceInstallDir, serviceBinaryPath = oldDir, oldPath
		stopServiceForInstallFn, restartServiceFn = oldStop, oldRestart
		ensureRootDir, labelServiceBinary = oldRoots, oldLabel
		ensureInstalledDirectory = oldEnsureDir
	})
	ensureRootDir = func(string, int, os.FileMode) error { return nil }
	ensureInstalledDirectory = func(string) error { return nil }
	serviceInstallDir = func() string { return "" } // per subtest
	serviceBinaryPath = func() string { return "" } // per subtest
	stopServiceForInstallFn = func() (bool, error) { return true, nil }

	for _, tc := range []struct {
		name       string
		failCopy   bool
		labelError error
	}{
		{name: "binary copy fails", failCopy: true},
		{name: "label fails after copy", labelError: errors.New("label failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			srcDir := filepath.Join(base, "src")
			dstDir := filepath.Join(base, "service")
			for _, dir := range []string{srcDir, dstDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			src := filepath.Join(srcDir, "masir")
			if err := os.WriteFile(src, []byte("new binary"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"geoip.dat", "geosite.dat"} {
				if err := os.WriteFile(filepath.Join(srcDir, name), []byte("geo"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(dstDir, "masir")
			if tc.failCopy {
				if err := os.Mkdir(bin, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			serviceInstallDir = func() string { return dstDir }
			serviceBinaryPath = func() string { return bin }
			labelServiceBinary = func(string) error { return tc.labelError }
			restarts := 0
			restartServiceFn = func() error { restarts++; return nil }

			if _, err := installBinary(src); err == nil {
				t.Fatal("installBinary succeeded despite injected failure")
			}
			if restarts != 1 {
				t.Fatalf("restarts = %d, want 1 so the stopped service isn't left down", restarts)
			}
		})
	}
}

func TestSyncServiceRestartsServiceOnLaterFailure(t *testing.T) {
	oldPath := serviceBinaryPath
	oldStop, oldRestart := stopServiceForInstallFn, restartServiceFn
	oldLabel := labelServiceBinary
	t.Cleanup(func() {
		serviceBinaryPath = oldPath
		stopServiceForInstallFn, restartServiceFn = oldStop, oldRestart
		labelServiceBinary = oldLabel
	})
	dir := t.TempDir()
	src := filepath.Join(dir, "new-masir")
	dst := filepath.Join(dir, "masir")
	if err := os.WriteFile(src, []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	serviceBinaryPath = func() string { return dst }
	stopServiceForInstallFn = func() (bool, error) { return true, nil }
	restarts := 0
	restartServiceFn = func() error { restarts++; return nil }
	labelServiceBinary = func(string) error { return errors.New("label failed") }

	if err := syncService(src, ""); err == nil {
		t.Fatal("syncService succeeded despite label failure")
	}
	if restarts != 1 {
		t.Fatalf("restarts = %d, want 1 so the stopped service isn't left down", restarts)
	}
}

func TestEnsurePrivilegedCancellationIsReportedAsCancelled(t *testing.T) {
	oldClient := cachedClient
	oldElevated, oldStart, oldWait := elevated, startElevatedDaemonFn, privilegedWait
	t.Cleanup(func() {
		cachedClient = oldClient
		elevated, startElevatedDaemonFn, privilegedWait = oldElevated, oldStart, oldWait
	})
	home := t.TempDir()
	switch runtime.GOOS {
	case "darwin":
		t.Setenv("HOME", home)
	case "windows":
		t.Setenv("AppData", home)
	default:
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("HOME", home)
	}
	cachedClient = &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
		return &pb.GetStatusResponse{Status: &pb.Status{Privileged: false}}, nil
	}}
	elevated = func() bool { return true }
	started, waited := false, false
	startElevatedDaemonFn = func(string, bool, *os.File) error {
		started = true
		return nil
	}
	privilegedWait = func(func() bool, time.Duration, string) error {
		waited = true
		return context.Canceled
	}

	var runErr error
	_, _ = captureCommandOutput(t, func() error {
		runErr = ensurePrivileged(tunNeedsPrivilege)
		return nil
	})
	if !started || !waited {
		t.Fatalf("started=%v waited=%v; ensurePrivileged didn't reach the wait", started, waited)
	}
	if !errors.Is(runErr, context.Canceled) || errors.Is(runErr, errReported) {
		t.Fatalf("err = %v, want context.Canceled (not errReported)", runErr)
	}
	var code int
	_, _ = captureCommandOutput(t, func() error {
		code = report(runErr)
		return nil
	})
	if code != 130 {
		t.Fatalf("report exit = %d, want 130 for cancellation", code)
	}
}
