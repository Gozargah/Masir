package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRCScript(t *testing.T) {
	s := openrcScript("/usr/local/lib/masir/masir", 1000)
	for _, want := range []string{
		"#!/sbin/openrc-run\n",
		"supervisor=supervise-daemon\n",
		`command="/usr/local/lib/masir/masir"`,
		`command_args="daemon run --user 1000"`,
		`supervise_daemon_args="--env MASIR_SUPERVISOR=openrc"`,
		`retry="TERM/10/KILL/5"`,
		"no_new_privs=yes",
		`error_log="/var/log/masird.log"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script is missing %q:\n%s", want, s)
		}
	}
	path := filepath.Join(t.TempDir(), "masird")
	if err := os.WriteFile(path, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v: %s", err, out)
	}
	if got := definedUser(path); got != "1000" {
		t.Errorf("definedUser = %q, want 1000", got)
	}
}

// start_pre works out what to drop from the kernel's last capability. It is run here as
// OpenRC does, with a supervise-daemon that takes the option or not.
func TestOpenRCScriptKeepsFiveCapabilities(t *testing.T) {
	if _, err := os.Stat("/proc/sys/kernel/cap_last_cap"); err != nil {
		t.Skip(err)
	}
	for _, supported := range []bool{true, false} {
		dir := t.TempDir()
		script := filepath.Join(dir, "masird")
		if err := os.WriteFile(script, []byte(openrcScript("/x/masir", 1000)), 0o755); err != nil {
			t.Fatal(err)
		}
		// A program and not a function: dash, which is sh on Debian and Ubuntu, allows no
		// hyphen in a function's name.
		fake := "#!/bin/sh\nexit " + map[bool]string{true: "0", false: "1"}[supported] + "\n"
		if err := os.WriteFile(filepath.Join(dir, "supervise-daemon"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", `ewarn() { echo "warned"; }; modprobe() { :; }
RC_SVCNAME=masird; . "$0"; start_pre; echo "caps=$capabilities"`, script)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		got := string(out)
		if !supported {
			if !strings.Contains(got, "warned") || !strings.HasSuffix(got, "caps=\n") {
				t.Errorf("without support: %q, want a warning and no capabilities", got)
			}
			continue
		}
		dropped := strings.Split(strings.TrimSpace(strings.TrimPrefix(got, "caps=")), ",")
		for _, kept := range []string{"!0", "!1", "!10", "!12", "!19"} {
			for _, d := range dropped {
				if d == kept {
					t.Errorf("%s is dropped", kept)
				}
			}
		}
		if len(dropped) < 30 || dropped[0] != "!2" {
			t.Errorf("dropped = %v", dropped)
		}
	}
}

// fakeOpenRC logs every rc-service and rc-update call. The service counts as started
// unless STATUS_EXIT says otherwise, and FAIL names an action that fails.
func fakeOpenRC(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OPENRC_LOG", log)
	t.Setenv("STATUS_EXIT", "0")
	t.Setenv("FAIL", "none")
	script := `#!/bin/sh
echo "${0##*/} $*" >> "$OPENRC_LOG"
case " $* " in
*" status "*) exit "$STATUS_EXIT" ;;
*" $FAIL "*) echo "$FAIL failed"; exit 1 ;;
esac
`
	for _, name := range []string{"rc-service", "rc-update"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

func TestOpenRCInstall(t *testing.T) {
	log := fakeOpenRC(t)
	path := filepath.Join(t.TempDir(), "masird")
	if err := openrcService.install(path, "script"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("script mode = %v, %v; want 0755", fi, err)
	}
	want := "rc-update --quiet add masird default\nrc-service --quiet masird restart\n"
	if got := readFileString(t, log); got != want {
		t.Fatalf("ran\n%s\nwant\n%s", got, want)
	}
}

func TestFailedOpenRCInstallLeavesNoScript(t *testing.T) {
	fakeOpenRC(t)
	t.Setenv("FAIL", "restart")
	path := filepath.Join(t.TempDir(), "masird")
	if err := openrcService.install(path, "script"); err == nil {
		t.Fatal("install succeeded although the service didn't start")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the script stayed: %v", err)
	}
}

func TestOpenRCSyncRestartsOnlyForAChange(t *testing.T) {
	log := fakeOpenRC(t)
	path := filepath.Join(t.TempDir(), "masird")
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if restarted, err := openrcService.apply(path, "old", false); err != nil || restarted {
		t.Fatalf("unchanged: restarted=%v err=%v", restarted, err)
	}
	if restarted, err := openrcService.apply(path, "new", false); err != nil || !restarted {
		t.Fatalf("changed: restarted=%v err=%v", restarted, err)
	}
	want := "rc-service --quiet masird status\nrc-service --quiet masird restart\n"
	if got := readFileString(t, log); got != want {
		t.Fatalf("ran\n%s\nwant\n%s", got, want)
	}

	t.Setenv("FAIL", "restart")
	if _, err := openrcService.apply(path, "broken", false); err == nil {
		t.Fatal("a failed restart was not reported")
	}
	if got := readFileString(t, path); got != "new" {
		t.Fatalf("script = %q, want the previous one back", got)
	}
}

// Without its script nothing could stop the service, so a service that won't stop keeps it.
func TestOpenRCUninstallKeepsTheScriptOfARunningService(t *testing.T) {
	fakeOpenRC(t)
	path := filepath.Join(t.TempDir(), "masird")
	if err := os.WriteFile(path, []byte("script"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIL", "stop")
	if err := openrcService.uninstall(path); err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("err = %v, want why the service didn't stop", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the script is gone while the service runs: %v", err)
	}
	t.Setenv("STATUS_EXIT", "3") // it was stopped already
	if err := openrcService.uninstall(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the script stayed: %v", err)
	}
}

func TestWithoutAServiceManagerEnableSaysHowToRun(t *testing.T) {
	old := serviceIsSupported
	t.Cleanup(func() { serviceIsSupported = old })
	serviceIsSupported = func() bool { return false }
	for user, want := range map[string]string{"1000": "masir daemon run --user 1000", "0": "masir daemon run --user 0"} {
		err := enableService(user, false)
		ue, ok := asUserError(err)
		if !ok || !errors.Is(err, errNoService) || len(ue.advice.cmds) != 1 || ue.advice.cmds[0] != want {
			t.Errorf("user %s: %v, want %q", user, err, want)
		}
	}
}
