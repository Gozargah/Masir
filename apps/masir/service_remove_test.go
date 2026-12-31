//go:build !windows

package main

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// Removing the service stops its daemon before anything else is touched, and only then
// unloads it. A supervisor's own stop (bootout, disable --now) answers while the daemon
// it stopped still holds the proxy port, and the app starts the bundle daemon the moment
// the removal returns: that ordering is the bug the sequence exists to prevent.
func stubServiceInstalled(t *testing.T) {
	t.Helper()
	old := serviceIsInstalled
	serviceIsInstalled = func() bool { return true }
	t.Cleanup(func() { serviceIsInstalled = old })
}

// With no service installed, disable is a no-op: it doesn't prompt, delete the
// install directory, or wait for ports a background daemon may still hold.
func TestRemovingWithoutAnInstalledServiceDoesNothing(t *testing.T) {
	oldElevated, oldElevate := elevated, elevate
	oldStop, oldUninstall, oldWait, oldRemove := stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	oldInstalled := serviceIsInstalled
	t.Cleanup(func() {
		elevated, elevate = oldElevated, oldElevate
		stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldStop, oldUninstall, oldWait, oldRemove
		serviceIsInstalled = oldInstalled
	})
	serviceIsInstalled = func() bool { return false }
	elevate = func(...string) error { t.Fatal("disable elevated with no service installed"); return nil }
	stopTheDaemon = func(string) error { t.Fatal("stopped a daemon with no service installed"); return nil }
	removeServiceFn = func() error { t.Fatal("removed a service that wasn't installed"); return nil }
	removeInstallDir = func() error { t.Fatal("removed the install directory with no service installed"); return nil }
	waitPortsFree = func(string, time.Duration) error { t.Fatal("waited for ports with no service installed"); return nil }

	out := updateOutput(t, func() error { return daemonDisable(args{}) })
	if !strings.Contains(out, "No masir service") {
		t.Fatalf("output = %q, want a no-service message", out)
	}
}

func TestRemovingTheServiceStopsItsDaemonFirst(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldStop, oldUninstall, oldWait, oldRemove := elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldElevated, oldStop, oldUninstall, oldWait, oldRemove
	})

	var order []string
	elevated = func() bool { return true }
	stopTheDaemon = func(sock string) error {
		order = append(order, "stop "+sock)
		return nil
	}
	removeServiceFn = func() error {
		order = append(order, "uninstall")
		return nil
	}
	waitPortsFree = func(user string, _ time.Duration) error {
		order = append(order, "ports "+user)
		return nil
	}
	removeInstallDir = func() error {
		order = append(order, "remove")
		return nil
	}

	if err := daemonDisable(args{flags: map[string][]string{"user": {"501"}}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop " + paths.PrivilegedSocketPath(501), "uninstall", "remove", "ports 501"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

// A port that stays taken is reported, because the daemon that replaces this one would
// otherwise start without the proxy the person was using.
func TestRemovingTheServiceReportsPortsItCouldNotFree(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldStop, oldUninstall, oldWait, oldRemove := elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldElevated, oldStop, oldUninstall, oldWait, oldRemove
	})

	elevated = func() bool { return true }
	stopTheDaemon = func(string) error { return nil }
	removeServiceFn = func() error { return nil }
	removeInstallDir = func() error { return nil }
	waitPortsFree = func(string, time.Duration) error {
		return errors.New("proxy: listen tcp 0.0.0.0:7890: bind: address already in use")
	}

	err := daemonDisable(args{flags: map[string][]string{"user": {"501"}}})
	if err == nil {
		t.Fatal("a port that stayed taken was reported as a clean removal")
	}
	var ue *userError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T, want the usual failure format", err)
	}
	if len(ue.advice.cmds) != 1 || ue.advice.cmds[0] != "masir connect" {
		t.Fatalf("advice = %v", ue.advice.cmds)
	}
	if !containsText(err.Error(), "7890") && !containsText(ue.advice.text, "7890") {
		t.Fatalf("the failure doesn't name the port: %v / %v", err, ue.advice)
	}
}

// --ports=false is the escape a script uses when it knows the ports are nobody's business.
func TestRemovingTheServiceCanSkipThePortWait(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldStop, oldUninstall, oldWait, oldRemove := elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldElevated, oldStop, oldUninstall, oldWait, oldRemove
	})

	elevated = func() bool { return true }
	stopTheDaemon = func(string) error { return nil }
	removeServiceFn = func() error { return nil }
	removeInstallDir = func() error { return nil }
	called := false
	waitPortsFree = func(string, time.Duration) error {
		called = true
		return nil
	}

	if err := daemonDisable(args{flags: map[string][]string{"user": {"501"}, "ports": {"false"}}}); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("the port wait ran although it was turned off")
	}
}

// --stopped is what the app uses when it already asked the daemon to stop over the socket:
// asking twice would wait out the timeout the first stop's answer had already covered.
func TestRemovingTheServiceCanSkipTheSocketStop(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldStop, oldUninstall, oldWait, oldRemove := elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldElevated, oldStop, oldUninstall, oldWait, oldRemove
	})

	elevated = func() bool { return true }
	stopped := false
	stopTheDaemon = func(string) error {
		stopped = true
		return nil
	}
	removeServiceFn = func() error { return nil }
	removeInstallDir = func() error { return nil }
	waitPortsFree = func(string, time.Duration) error { return nil }

	if err := daemonDisable(args{flags: map[string][]string{"user": {"501"}, "stopped": {"true"}}}); err != nil {
		t.Fatal(err)
	}
	if stopped {
		t.Fatal("the daemon was stopped although the caller said it already was")
	}
}

// A removal that ran through sudo must still name the user the service serves. sudo sets
// the real uid to 0 as well, so os.Getuid() is root here; the daemon serves SUDO_UID.
// Naming root would stop and wait for a daemon that isn't there.
func TestRemovingTheServiceServesTheUserBehindSudo(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldStop, oldUninstall, oldWait, oldRemove := elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		elevated, stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldElevated, oldStop, oldUninstall, oldWait, oldRemove
	})

	elevated = func() bool { return true }
	stopTheDaemon = func(string) error { return nil }
	removeServiceFn = func() error { return nil }
	removeInstallDir = func() error { return nil }
	var waitedFor string
	waitPortsFree = func(user string, _ time.Duration) error {
		waitedFor = user
		return nil
	}

	// No --user and nothing readable in the definition. SUDO_UID is what sudo left behind.
	stubMachine(t, "", "")
	stubServiceInstalled(t)
	t.Setenv("SUDO_UID", "501")
	if err := daemonDisable(args{}); err != nil {
		t.Fatal(err)
	}
	if waitedFor != "501" {
		t.Fatalf("waited for user %q, want the user sudo served (501)", waitedFor)
	}
}

// Whom a removal names: --user, then the installed definition, then the account behind
// sudo, and root only when root is the person. The stop, the wait and the settings all
// follow it, so a wrong one leaves the old daemon holding the ports.
func TestRemovingTheServiceNamesTheUserItServes(t *testing.T) {
	oldStop, oldUninstall, oldWait, oldRemove := stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir
	t.Cleanup(func() {
		stopTheDaemon, removeServiceFn, waitPortsFree, removeInstallDir = oldStop, oldUninstall, oldWait, oldRemove
	})
	removeServiceFn = func() error { return nil }
	removeInstallDir = func() error { return nil }
	for _, tc := range []struct{ name, flag, defined, sudoUID, want string }{
		{name: "--user wins", flag: "501", defined: "502", sudoUID: "503", want: "501"},
		{name: "the definition", defined: "502", sudoUID: "503", want: "502"},
		{name: "a definition that serves root", defined: "0", sudoUID: "503", want: "0"},
		{name: "the account behind sudo", sudoUID: "503", want: "503"},
		{name: "root itself", want: "0"},
		{name: "root's own sudo", sudoUID: "0", want: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubMachine(t, tc.defined, "")
			stubServiceInstalled(t)
			stubRoot(t, true, tc.sudoUID)
			var stopped, waited string
			stopTheDaemon = func(sock string) error { stopped = sock; return nil }
			waitPortsFree = func(user string, _ time.Duration) error { waited = user; return nil }
			a := args{}
			if tc.flag != "" {
				a.flags = map[string][]string{"user": {tc.flag}}
			}
			if err := daemonDisable(a); err != nil {
				t.Fatal(err)
			}
			uid, _ := strconv.Atoi(tc.want)
			if waited != tc.want || stopped != paths.PrivilegedSocketPath(uid) {
				t.Fatalf("waited for %q and stopped %s, want user %s", waited, stopped, tc.want)
			}
		})
	}
}

// The elevated copy is a new process, so the skip options have to be forwarded with it:
// a `--ports=false` typed at the prompt must not become a port wait after sudo.
func TestRemovingTheServiceForwardsTheSkipOptionsWhenElevating(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldElevate := elevated, elevate
	t.Cleanup(func() { elevated, elevate = oldElevated, oldElevate })

	elevated = func() bool { return false }
	var argv []string
	elevate = func(args ...string) error {
		argv = args
		return nil
	}

	if err := daemonDisable(args{flags: map[string][]string{"ports": {"false"}, "stopped": {"true"}}}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--ports=false") {
		t.Fatalf("argv = %v, want --ports=false forwarded", argv)
	}
	if !strings.Contains(joined, "--stopped") {
		t.Fatalf("argv = %v, want --stopped forwarded", argv)
	}
	if !strings.Contains(joined, "--user") {
		t.Fatalf("argv = %v, want --user forwarded", argv)
	}
}

// The defaults are not forwarded: the elevated copy waits for ports and stops the daemon,
// which is what an unqualified removal means.
func TestRemovingTheServiceDoesNotForwardDefaults(t *testing.T) {
	stubServiceInstalled(t)
	oldElevated, oldElevate := elevated, elevate
	t.Cleanup(func() { elevated, elevate = oldElevated, oldElevate })

	elevated = func() bool { return false }
	var argv []string
	elevate = func(args ...string) error {
		argv = args
		return nil
	}

	if err := daemonDisable(args{}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "--ports") {
		t.Fatalf("argv = %v, want no --ports for the default", argv)
	}
	if strings.Contains(joined, "--stopped") {
		t.Fatalf("argv = %v, want no --stopped for the default", argv)
	}
}

func containsText(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// Only masir itself passes these, to the elevated copy of the command.
func TestDisableHelpHidesInternalFlags(t *testing.T) {
	out, _, code := runJSONCommand(t, &jsonCommandDaemon{}, "daemon", "disable", "--help")
	if code != 0 || !strings.Contains(out, "--user") {
		t.Fatalf("exit %d, help = %q", code, out)
	}
	for _, flag := range []string{"--ports", "--stopped"} {
		if strings.Contains(out, flag) {
			t.Errorf("help shows %s:\n%s", flag, out)
		}
	}
}
