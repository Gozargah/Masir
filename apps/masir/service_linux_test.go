//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// These tests are about systemd, whatever runs the machine they are on.
func installLinuxService(path, text string) error { return systemdService.install(path, text) }

func applyLinuxServiceDefinition(path, text string, retry bool) (bool, error) {
	return systemdService.apply(path, text, retry)
}

// The daemon ends its streams and exits on SIGTERM; the unit only needs a bound for a stop
// that can't finish, so `systemctl stop`/`restart` never waits systemd's 90s default.
func TestServiceUnitBoundsTheStop(t *testing.T) {
	u := serviceUnit("/usr/local/lib/masir/masir", 1000)
	for _, want := range []string{
		"ExecStart=/usr/local/lib/masir/masir daemon run --user 1000",
		"TimeoutStopSec=10",
		"Restart=on-failure",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("unit is missing %q:\n%s", want, u)
		}
	}
}

func TestServiceUnitLeavesMemoryLimitsToSystemPolicy(t *testing.T) {
	u := serviceUnit("/usr/local/lib/masir/masir", 1000)
	for _, setting := range []string{"GOMEMLIMIT=", "MemoryHigh=", "MemoryMax="} {
		if strings.Contains(u, setting) {
			t.Errorf("service unit forces %s", setting)
		}
	}
}

// An update replaces the service's own binary and the geo data beside it, which
// ProtectSystem=full would otherwise make read-only.
func TestServiceUnitKeepsTheInstallDirectoryWritable(t *testing.T) {
	u := serviceUnit("/usr/local/lib/masir/masir", 1000)
	for _, want := range []string{
		"NoNewPrivileges=yes",
		"PrivateTmp=yes",
		"ProtectSystem=full",
		"CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_SYS_PTRACE",
		"ReadWritePaths=-" + service.InstallDir(),
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("unit is missing %q:\n%s", want, u)
		}
	}
}

// An update reconciles the unit: only a definition that actually changed is written, and
// the caller knows whether it has to reload and restart.
func TestWriteServiceDefinitionOnlyWritesChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masird.service")
	changed, err := writeServiceDefinition(path, "one")
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	changed, err = writeServiceDefinition(path, "one")
	if err != nil || changed {
		t.Fatalf("same text: changed=%v err=%v", changed, err)
	}
	changed, err = writeServiceDefinition(path, "two")
	if err != nil || !changed {
		t.Fatalf("changed text: changed=%v err=%v", changed, err)
	}
	if got, _ := os.ReadFile(path); string(got) != "two" {
		t.Fatalf("file = %q", got)
	}
}

func TestRetryServiceDefinitionReloadsAnUnchangedUnit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "masird.service")
	if err := os.WriteFile(path, []byte("current unit"), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "commands")
	t.Setenv("PATH", dir)
	t.Setenv("SYSTEMCTL_LOG", logPath)
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if restarted, err := applyLinuxServiceDefinition(path, "current unit", false); err != nil || restarted {
		t.Fatalf("ordinary sync: restarted=%v err=%v", restarted, err)
	}
	if restarted, err := applyLinuxServiceDefinition(path, "current unit", true); err != nil || !restarted {
		t.Fatalf("retry: restarted=%v err=%v", restarted, err)
	}
	want := "daemon-reload\nis-active --quiet masird.service\nrestart masird.service\n"
	if got, err := os.ReadFile(logPath); err != nil || string(got) != want {
		t.Fatalf("systemctl commands = %q, err=%v", got, err)
	}
}

func fakeSystemctl(t *testing.T, failCommand string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "systemctl.log")
	t.Setenv("PATH", dir)
	t.Setenv("SYSTEMCTL_LOG", logPath)
	t.Setenv("FAIL_SYSTEMCTL", failCommand)
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"$SYSTEMCTL_LOG\"\n" +
		"if [ \"$1\" = \"$FAIL_SYSTEMCTL\" ]; then exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return logPath
}

func TestFailedLinuxInstallRemovesDefinitionAndDisables(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fail      string
		wantLines string
	}{
		{
			name: "enable fails",
			fail: "enable",
			wantLines: "daemon-reload\n" +
				"enable masird.service\n",
		},
		{
			name: "restart fails",
			fail: "restart",
			wantLines: "daemon-reload\n" +
				"enable masird.service\n" +
				"restart masird.service\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logPath := fakeSystemctl(t, tc.fail)
			dir := t.TempDir()
			path := filepath.Join(dir, "masird.service")
			if err := installLinuxService(path, "new unit"); err == nil {
				t.Fatal("installLinuxService succeeded despite failure")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("failed install left %s installed: %v", path, err)
			}
			out, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			got := string(out)
			if !strings.HasPrefix(got, tc.wantLines) ||
				!strings.Contains(got, "disable masird.service") ||
				!strings.HasSuffix(got, "daemon-reload\n") {
				t.Fatalf("systemctl log =\n%s\nwant prefix %q and cleanup disable/reload", got, tc.wantLines)
			}
		})
	}
}

func TestFailedLinuxInstallRestoresPreviousDefinition(t *testing.T) {
	fakeSystemctl(t, "restart")
	dir := t.TempDir()
	path := filepath.Join(dir, "masird.service")
	const previous = "previous unit"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installLinuxService(path, "new unit"); err == nil {
		t.Fatal("installLinuxService succeeded despite failure")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != previous {
		t.Fatalf("unit = %q, %v; want previous restored", got, err)
	}
}

// statefulSystemctl fakes systemctl with configurable prior active/enabled state
// and failure injection, logging every command to a temp file.
func statefulSystemctl(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "systemctl.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SYSTEMCTL_LOG", logPath)
	t.Setenv("SYSTEMCTL_RESTARTS", filepath.Join(dir, "restarts"))
	t.Setenv("SYSTEMCTL_FAILED_RELOAD", filepath.Join(dir, "reload-failed"))
	t.Setenv("ACTIVE_EXIT", "1")
	t.Setenv("ENABLED_EXIT", "1")
	t.Setenv("FAIL_RESTART_CALL", "")
	t.Setenv("FAIL_RESTART_ALL", "")
	t.Setenv("FAIL_RELOAD_ONCE", "")
	t.Setenv("FAIL_RELOAD_ALL", "")
	t.Setenv("FAIL_ENABLE", "")
	t.Setenv("FAIL_DISABLE", "")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$SYSTEMCTL_LOG"
case "$1" in
  is-active) exit "${ACTIVE_EXIT:-1}" ;;
  is-enabled) exit "${ENABLED_EXIT:-1}" ;;
  daemon-reload)
    if [ -n "${FAIL_RELOAD_ALL:-}" ]; then exit 1; fi
    if [ -n "${FAIL_RELOAD_ONCE:-}" ] && [ ! -f "$SYSTEMCTL_FAILED_RELOAD" ]; then
      touch "$SYSTEMCTL_FAILED_RELOAD"
      exit 1
    fi
    exit 0 ;;
  enable)
    if [ -n "${FAIL_ENABLE:-}" ]; then exit 1; fi
    exit 0 ;;
  disable)
    if [ -n "${FAIL_DISABLE:-}" ]; then exit 1; fi
    exit 0 ;;
  restart)
    n=$(cat "$SYSTEMCTL_RESTARTS" 2>/dev/null || echo 0)
    n=$((n+1))
    echo "$n" > "$SYSTEMCTL_RESTARTS"
    if [ -n "${FAIL_RESTART_ALL:-}" ]; then exit 1; fi
    if [ -n "${FAIL_RESTART_CALL:-}" ] && [ "$n" -eq "$FAIL_RESTART_CALL" ]; then exit 1; fi
    exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return logPath
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFailedLinuxInstallRestoresRunningServiceAndEnabledState(t *testing.T) {
	logPath := statefulSystemctl(t)
	t.Setenv("ACTIVE_EXIT", "0")
	t.Setenv("ENABLED_EXIT", "0")
	t.Setenv("FAIL_RESTART_CALL", "1")
	dir := t.TempDir()
	path := filepath.Join(dir, "masird.service")
	const previous = "previous unit"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	err := installLinuxService(path, "new unit")
	if err == nil {
		t.Fatal("installLinuxService succeeded despite restart failure")
	}
	if got, _ := os.ReadFile(path); string(got) != previous {
		t.Fatalf("unit = %q, want previous restored", got)
	}
	if restarts := readFileString(t, os.Getenv("SYSTEMCTL_RESTARTS")); restarts != "2\n" {
		t.Fatalf("restart calls = %q, want the failed restart and the rollback restart", restarts)
	}
	log := readFileString(t, logPath)
	wantPrefix := "is-active --quiet masird.service\n" +
		"is-enabled --quiet masird.service\n" +
		"daemon-reload\n" +
		"enable masird.service\n" +
		"restart masird.service\n" +
		"daemon-reload\n" +
		"enable masird.service\n" +
		"restart masird.service\n"
	if log != wantPrefix {
		t.Fatalf("systemctl log =\n%s\nwant\n%s", log, wantPrefix)
	}
}

func TestFailedLinuxInstallRestoresDisabledState(t *testing.T) {
	logPath := statefulSystemctl(t)
	t.Setenv("ACTIVE_EXIT", "0")
	t.Setenv("ENABLED_EXIT", "1")
	t.Setenv("FAIL_RESTART_CALL", "1")
	dir := t.TempDir()
	path := filepath.Join(dir, "masird.service")
	const previous = "previous unit"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installLinuxService(path, "new unit"); err == nil {
		t.Fatal("installLinuxService succeeded despite restart failure")
	}
	log := readFileString(t, logPath)
	if !strings.Contains(log, "daemon-reload\nenable masird.service\nrestart masird.service\ndaemon-reload\ndisable masird.service\nrestart masird.service\n") {
		t.Fatalf("rollback did not restore disabled state and running service:\n%s", log)
	}
}

func TestFailedLinuxInstallReportsRollbackFailure(t *testing.T) {
	statefulSystemctl(t)
	t.Setenv("ACTIVE_EXIT", "0")
	t.Setenv("ENABLED_EXIT", "0")
	t.Setenv("FAIL_RESTART_ALL", "1")
	dir := t.TempDir()
	path := filepath.Join(dir, "masird.service")
	const previous = "previous unit"
	if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	err := installLinuxService(path, "new unit")
	if err == nil {
		t.Fatal("installLinuxService succeeded despite restart failure")
	}
	if !strings.Contains(err.Error(), "rolling back") || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("err = %v, want the rollback restart failure surfaced", err)
	}
	if got, _ := os.ReadFile(path); string(got) != previous {
		t.Fatalf("unit = %q, want previous restored", got)
	}
}

func TestApplyLinuxServiceDefinitionRestoresPreviousDefinitionOnFailure(t *testing.T) {
	t.Run("restart failure restores old unit and running service", func(t *testing.T) {
		logPath := statefulSystemctl(t)
		t.Setenv("ACTIVE_EXIT", "0")
		t.Setenv("ENABLED_EXIT", "0")
		t.Setenv("FAIL_RESTART_CALL", "1")
		dir := t.TempDir()
		path := filepath.Join(dir, "masird.service")
		const previous = "previous unit"
		if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
			t.Fatal(err)
		}
		restarted, err := applyLinuxServiceDefinition(path, "new unit", false)
		if !errors.As(err, new(serviceBackError)) || restarted {
			t.Fatalf("applyLinuxServiceDefinition = %v, %v; want a failure after which the service is back", restarted, err)
		}
		if got, _ := os.ReadFile(path); string(got) != previous {
			t.Fatalf("unit = %q, want previous restored", got)
		}
		want := "is-active --quiet masird.service\n" +
			"daemon-reload\n" +
			"restart masird.service\n" +
			"daemon-reload\n" +
			"restart masird.service\n"
		if got := readFileString(t, logPath); got != want {
			t.Fatalf("systemctl log =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("reload failure restores old unit", func(t *testing.T) {
		logPath := statefulSystemctl(t)
		t.Setenv("ACTIVE_EXIT", "1")
		t.Setenv("FAIL_RELOAD_ONCE", "1")
		dir := t.TempDir()
		path := filepath.Join(dir, "masird.service")
		const previous = "previous unit"
		if err := os.WriteFile(path, []byte(previous), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := applyLinuxServiceDefinition(path, "new unit", false); err == nil || errors.As(err, new(serviceBackError)) {
			t.Fatalf("applyLinuxServiceDefinition = %v; want a failure without a service that is back", err)
		}
		if got, _ := os.ReadFile(path); string(got) != previous {
			t.Fatalf("unit = %q, want previous restored", got)
		}
		want := "is-active --quiet masird.service\ndaemon-reload\ndaemon-reload\n"
		if got := readFileString(t, logPath); got != want {
			t.Fatalf("systemctl log =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("the service is back although the rest of the rollback failed", func(t *testing.T) {
		statefulSystemctl(t)
		t.Setenv("ACTIVE_EXIT", "0")
		t.Setenv("FAIL_RELOAD_ALL", "1")
		path := filepath.Join(t.TempDir(), "masird.service")
		if err := os.WriteFile(path, []byte("previous unit"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := applyLinuxServiceDefinition(path, "new unit", false)
		if !errors.As(err, new(serviceBackError)) || !strings.Contains(err.Error(), "rolling back") {
			t.Fatalf("applyLinuxServiceDefinition = %v; want both failures, and a service that is back", err)
		}
		t.Setenv("FAIL_RESTART_ALL", "1")
		if _, err := applyLinuxServiceDefinition(path, "new unit", false); err == nil || errors.As(err, new(serviceBackError)) {
			t.Fatalf("applyLinuxServiceDefinition = %v; want a failure without a service that is back", err)
		}
	})

	t.Run("failure with no previous unit removes new file", func(t *testing.T) {
		statefulSystemctl(t)
		t.Setenv("FAIL_RELOAD_ONCE", "1")
		path := filepath.Join(t.TempDir(), "masird.service")
		if _, err := applyLinuxServiceDefinition(path, "new unit", false); err == nil {
			t.Fatal("applyLinuxServiceDefinition succeeded despite reload failure")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("failed sync left %s installed: %v", path, err)
		}
	})
}
