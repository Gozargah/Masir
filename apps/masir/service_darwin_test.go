//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

func TestServicePlistLeavesGoMemoryLimitToRuntime(t *testing.T) {
	if strings.Contains(servicePlist(service.BinaryPath(), 501), "GOMEMLIMIT") {
		t.Fatal("service plist forces a Go memory limit")
	}
}

// Login Items shows a legacy daemon's executable icon. A bare binary gets it from a
// resource fork and the FinderInfo custom-icon flag, which updates must re-apply.
func TestApplyFileIconSetsTheServiceIcon(t *testing.T) {
	dir := t.TempDir()
	rsrc := bytes.Repeat([]byte{1, 2, 3, 4}, 16)
	info := make([]byte, 32)
	info[8] = 0x04 // kHasCustomIcon in the Finder flags
	if err := os.WriteFile(filepath.Join(dir, "AppIcon.rsrc"), rsrc, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "FinderInfo.bin"), info, 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "Masir")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	applyFileIcon(bin, dir)
	for _, c := range []struct {
		attr string
		want []byte
	}{
		{"com.apple.ResourceFork", rsrc},
		{"com.apple.FinderInfo", info},
	} {
		buf := make([]byte, len(c.want)+16)
		n, err := unix.Getxattr(bin, c.attr, buf)
		if err != nil || !bytes.Equal(buf[:n], c.want) {
			t.Fatalf("%s = %x, %v; want %x", c.attr, buf[:n], err, c.want)
		}
	}
}

// The legacy Login Items row falls back to the executable's name; capitalize it.
func TestServiceBinaryIsNamedMasir(t *testing.T) {
	if got := filepath.Base(service.BinaryPath()); got != "Masir" {
		t.Fatalf("service binary = %q, want Masir", got)
	}
}

func TestInstallServiceRemovesDefinitionWhenBootstrapFails(t *testing.T) {
	oldPath, oldBootout, oldBoot, oldXattr := darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr
	t.Cleanup(func() {
		darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr = oldPath, oldBootout, oldBoot, oldXattr
	})
	path := filepath.Join(t.TempDir(), "com.masir.masird.plist")
	darwinDefinitionPath = func() string { return path }
	darwinBootout = func() error { return nil }
	darwinClearXattr = func(string) {}
	darwinBootstrap = func() error { return errors.New("bootstrap failed") }

	if err := installService("/bin/masir", "501"); err == nil {
		t.Fatal("installService succeeded despite bootstrap failure")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed install left %s installed: %v", path, err)
	}
}

func TestInstallServiceRestoresPreviousDefinitionWhenBootstrapFails(t *testing.T) {
	oldPath, oldBootout, oldBoot, oldXattr := darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr
	t.Cleanup(func() {
		darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr = oldPath, oldBootout, oldBoot, oldXattr
	})
	path := filepath.Join(t.TempDir(), "com.masir.masird.plist")
	const previous = "previous plist"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	darwinDefinitionPath = func() string { return path }
	darwinBootout = func() error { return nil }
	darwinClearXattr = func(string) {}
	calls := 0
	darwinBootstrap = func() error {
		calls++
		if calls == 1 {
			return errors.New("new definition failed")
		}
		return nil
	}

	if err := installService("/bin/masir", "501"); err == nil {
		t.Fatal("installService succeeded despite bootstrap failure")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != previous {
		t.Fatalf("definition = %q, %v; want previous restored", got, err)
	}
	if calls < 2 {
		t.Fatalf("bootstrap calls = %d, want previous definition loaded again", calls)
	}
}

func TestApplyServiceDefinitionRestoresPreviousDefinitionOnFailure(t *testing.T) {
	oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore := darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap
	t.Cleanup(func() {
		darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap = oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore
	})
	path := filepath.Join(t.TempDir(), "com.masir.masird.plist")
	const previous = "previous plist"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	darwinDefinitionPath = func() string { return path }
	darwinBootout = func() error { return nil }
	darwinClearXattr = func(string) {}
	darwinServiceRunning = func() (bool, error) { return true, nil }
	calls := 0
	darwinBootstrap = func() error {
		calls++
		if calls == 1 {
			return errors.New("new definition failed")
		}
		return nil
	}
	darwinRestoreBootstrap = func() error { return darwinBootstrap() }

	if err := applyServiceDefinition(path, "new plist", false); !errors.As(err, new(serviceBackError)) {
		t.Fatalf("applyServiceDefinition = %v, want a failure after which the service is back", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != previous {
		t.Fatalf("definition = %q, %v; want previous restored", got, err)
	}
	if calls < 2 {
		t.Fatalf("bootstrap calls = %d, want the previous running service reloaded", calls)
	}
}

func TestApplyServiceDefinitionReportsRestoreFailure(t *testing.T) {
	oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore := darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap
	t.Cleanup(func() {
		darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap = oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore
	})
	path := filepath.Join(t.TempDir(), "com.masir.masird.plist")
	if err := os.WriteFile(path, []byte("previous plist"), 0o644); err != nil {
		t.Fatal(err)
	}
	darwinDefinitionPath = func() string { return path }
	darwinBootout = func() error { return nil }
	darwinClearXattr = func(string) {}
	darwinServiceRunning = func() (bool, error) { return true, nil }
	darwinBootstrap = func() error { return errors.New("new definition failed") }
	darwinRestoreBootstrap = func() error { return errors.New("old service refused to load") }

	err := applyServiceDefinition(path, "new plist", false)
	if err == nil || errors.As(err, new(serviceBackError)) || !strings.Contains(err.Error(), "restoring the previous service failed") || !strings.Contains(err.Error(), "old service refused to load") {
		t.Fatalf("err = %v, want both the bootstrap and restore failures", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "previous plist" {
		t.Fatalf("definition was not restored: %q", got)
	}
}

func TestInstallServiceRestoresPreviousServiceWhenAppCtxCanceled(t *testing.T) {
	oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore := darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap
	oldCtx := appCtx
	t.Cleanup(func() {
		darwinDefinitionPath, darwinBootout, darwinBootstrap, darwinClearXattr, darwinServiceRunning, darwinRestoreBootstrap = oldPath, oldBootout, oldBoot, oldXattr, oldRunning, oldRestore
		appCtx = oldCtx
	})
	for _, tc := range []struct {
		name       string
		launchExit string
		wantErrSub string
	}{
		{name: "restore bootstrap succeeds with fresh context", launchExit: "0"},
		{name: "restore bootstrap failure is reported", launchExit: "1", wantErrSub: "restoring the previous service failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "com.masir.masird.plist")
			const previous = "previous plist"
			if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
				t.Fatal(err)
			}
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			appCtx = canceled
			darwinDefinitionPath = func() string { return path }
			darwinBootout = func() error { return nil }
			darwinClearXattr = func(string) {}
			darwinBootstrap = bootstrap // initial load sees the canceled appCtx
			darwinRestoreBootstrap = oldRestore
			logPath := filepath.Join(dir, "launchctl.log")
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$LAUNCHCTL_LOG\"\nexit " + tc.launchExit + "\n"
			if err := os.WriteFile(filepath.Join(dir, "launchctl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("LAUNCHCTL_LOG", logPath)

			err := installService("/bin/masir", "501")
			if err == nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want the canceled initial bootstrap", err)
			}
			if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantErrSub)
			}
			if got, _ := os.ReadFile(path); string(got) != previous {
				t.Fatalf("definition = %q, want previous restored", got)
			}
			gotLog, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatalf("restore did not call launchctl with a fresh context: %v", readErr)
			}
			if want := "bootstrap system " + path + "\n"; string(gotLog) != want {
				t.Fatalf("launchctl log = %q, want %q", gotLog, want)
			}
		})
	}
}

func TestDaemonRollbackRestoresServiceIcon(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "Masir")
	prev := bin + ".previous"
	if err := os.WriteFile(prev, []byte("previous binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("current binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	rsrc := bytes.Repeat([]byte{5, 6, 7, 8}, 8)
	info := make([]byte, 32)
	info[8] = 0x04
	if err := os.WriteFile(filepath.Join(dir, "AppIcon.rsrc"), rsrc, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "FinderInfo.bin"), info, 0o644); err != nil {
		t.Fatal(err)
	}
	stop := func() (bool, error) { return false, nil }
	restart := func() error { return nil }
	label := func(string) error { return nil }
	if err := rollbackServiceBinary(bin, stop, restart, label); err != nil {
		t.Fatalf("rollbackServiceBinary = %v", err)
	}
	if got, err := os.ReadFile(bin); err != nil || string(got) != "previous binary" {
		t.Fatalf("binary = %q, %v", got, err)
	}
	for _, c := range []struct {
		attr string
		want []byte
	}{
		{"com.apple.ResourceFork", rsrc},
		{"com.apple.FinderInfo", info},
	} {
		buf := make([]byte, len(c.want)+16)
		n, err := unix.Getxattr(bin, c.attr, buf)
		if err != nil || !bytes.Equal(buf[:n], c.want) {
			t.Fatalf("%s = %x, %v; want %x", c.attr, buf[:n], err, c.want)
		}
	}
}
