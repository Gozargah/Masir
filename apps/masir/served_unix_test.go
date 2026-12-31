//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// stubRoot makes this process look like root, or not, with the uid sudo recorded.
func stubRoot(t *testing.T, root bool, sudoUID string) {
	t.Helper()
	old, above := elevated, accountAbove
	t.Cleanup(func() { elevated, accountAbove = old, above })
	elevated = func() bool { return root }
	accountAbove = func() string { return "0" }
	t.Setenv("SUDO_UID", sudoUID)
	t.Setenv("DOAS_USER", "")
	answer := sudoAnswer
	t.Cleanup(func() { sudoAnswer = answer })
	sudoAnswer.asked, sudoAnswer.refusal, sudoAnswer.told, sudoAnswer.slow = false, "", false, false
}

// stubMachine is a machine whose service serves the uid service, or that has no service
// and a root daemon for the uid daemon. No daemon answers the caller. Accounts are named
// after their uid, except root.
func stubMachine(t *testing.T, service, daemon string) {
	t.Helper()
	installed, definition, other, alive, name := serviceIsInstalled, serviceDefinitionPathFn, otherDaemonFn, daemonAliveFn, accountName
	t.Cleanup(func() {
		serviceIsInstalled, serviceDefinitionPathFn, otherDaemonFn, daemonAliveFn, accountName = installed, definition, other, alive, name
	})
	path := filepath.Join(t.TempDir(), "definition")
	if service != "" {
		if err := os.WriteFile(path, []byte("ExecStart=masir daemon run --user "+service+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	serviceIsInstalled = func() bool { return service != "" }
	serviceDefinitionPathFn = func() string { return path }
	otherDaemonFn = func(uid string) string {
		if daemon == uid {
			return ""
		}
		return daemon
	}
	daemonAliveFn = func() bool { return false }
	accountName = func(uid string) string {
		if uid == "0" {
			return "root"
		}
		return "user" + uid
	}
}

func TestWhoMayRunAClientCommand(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	for _, tc := range []struct {
		name            string
		root            bool
		sudoUID         string
		service, daemon string
		path            string
		headline        string // of the refusal; empty when the command runs
		cmd             string // one of the commands it suggests
	}{
		{name: "a server's root", root: true},
		{name: "a server's root through its own sudo", root: true, sudoUID: "0"},
		{name: "root that the service serves", root: true, service: "0"},
		{name: "a user behind sudo", root: true, sudoUID: "501", headline: "This needs your normal user", cmd: "masir connect"},
		{name: "a user behind sudo with their service", root: true, sudoUID: "501", service: "501", headline: "This needs your normal user"},
		{name: "a user behind sudo where root is served", root: true, sudoUID: "501", service: "0",
			headline: "The masir service on this machine serves root, not user501.", cmd: "masir connect"},
		{name: "a root shell where a user is served", root: true, service: "501",
			headline: "The masir service on this machine serves user501, not root.", cmd: "su - user501 -c 'masir connect'"},
		{name: "a root shell beside a user's root daemon", root: true, daemon: "501",
			headline: "A masir daemon on this machine already serves user501, not root.", cmd: "su - user501 -c 'masir connect'"},
		{name: "a root shell restarts a user's service", root: true, service: "501", path: "masir daemon restart"},
		{name: "a root shell removes a user's service", root: true, service: "501", path: "masir daemon disable"},
		{name: "a root shell asks for the version", root: true, service: "501", path: "masir version"},
		{name: "a user", service: me},
		{name: "a user without a service"},
		{name: "a user where root is served", service: "0",
			headline: "The masir service on this machine serves root, not user" + me + ".", cmd: "masir connect"},
		{name: "a user beside root's daemon", daemon: "0", headline: "A masir daemon on this machine already serves root"},
		{name: "a user where another one is served", service: "99999", headline: "The masir service on this machine serves user99999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubMachine(t, tc.service, tc.daemon)
			stubRoot(t, tc.root, tc.sudoUID)
			if tc.path == "" {
				tc.path = "masir connect"
			}
			err := clientRefusal(tc.path)
			if tc.headline == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			ue, ok := asUserError(err)
			if !ok {
				t.Fatalf("err = %v, want a refusal", err)
			}
			if !strings.HasPrefix(ue.headline, tc.headline) || tc.cmd != "" && !slices.Contains(ue.advice.cmds, tc.cmd) {
				t.Errorf("refusal:\n%v\nwant %q and the command %q", ue, tc.headline, tc.cmd)
			}
		})
	}
}

// A daemon that already answers this account is used, whatever else runs here.
func TestADaemonOfOnesOwnIsUsed(t *testing.T) {
	stubMachine(t, "0", "")
	stubRoot(t, false, "")
	daemonAliveFn = func() bool { return true }
	if err := clientRefusal("masir status"); err != nil {
		t.Fatal(err)
	}
}

func TestInstallKeepsAnotherAccountsService(t *testing.T) {
	for _, tc := range []struct {
		name, service, daemon, target string
		refused                       bool
	}{
		{name: "a new machine", target: "0"},
		{name: "root again", service: "0", target: "0"},
		{name: "a user again", service: "501", target: "501"},
		{name: "root over a user", service: "501", target: "0", refused: true},
		{name: "a user over root", service: "0", target: "501", refused: true},
		{name: "root beside a user's root daemon", daemon: "501", target: "0", refused: true},
		{name: "a user beside root's daemon", daemon: "0", target: "501", refused: true},
		{name: "one user over another, as before", service: "501", target: "502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubMachine(t, tc.service, tc.daemon)
			if err := enableRefusal(tc.target); (err != nil) != tc.refused {
				t.Fatalf("err = %v, want refused=%v", err, tc.refused)
			}
		})
	}
}

// installSteps stubs what `daemon enable` does to the machine and returns whom it serves.
func installSteps(t *testing.T) *string {
	t.Helper()
	preflight, live, binary, install, ready, supported := preflightGeoForInstall, liveDaemonSocket, installBinaryFn, installServiceFn, waitServiceReadyFn, serviceIsSupported
	t.Cleanup(func() {
		preflightGeoForInstall, liveDaemonSocket, installBinaryFn, installServiceFn, waitServiceReadyFn, serviceIsSupported = preflight, live, binary, install, ready, supported
	})
	stop := stopTheDaemon
	t.Cleanup(func() { stopTheDaemon = stop })
	stopTheDaemon = func(string) error { return nil }
	served := "nobody"
	serviceIsSupported = func() bool { return true }
	preflightGeoForInstall = func(string) error { return nil }
	liveDaemonSocket = func() (string, bool) { return "", false }
	installBinaryFn = func(string) (string, error) { return "", nil }
	installServiceFn = func(_, user string) error { served = user; return nil }
	waitServiceReadyFn = func(string) error { return nil }
	return &served
}

func TestRootInstallsAServiceForItself(t *testing.T) {
	served := installSteps(t)
	stubMachine(t, "", "")
	stubRoot(t, true, "")
	if err := daemonEnable(args{}); err != nil {
		t.Fatal(err)
	}
	if *served != "0" {
		t.Fatalf("the service serves %q, want 0", *served)
	}
}

// `sudo masir daemon enable` doesn't say whether root or the account behind it is meant.
func TestInstallBehindSudoNeedsAUser(t *testing.T) {
	served := installSteps(t)
	stubMachine(t, "", "")
	stubRoot(t, true, "501")
	err := daemonEnable(args{})
	if ue, ok := asUserError(err); !ok || !slices.Contains(ue.advice.cmds, "masir daemon enable") || *served != "nobody" {
		t.Fatalf("err = %v, served %s; want a refusal", err, *served)
	}
	if err := daemonEnable(args{flags: map[string][]string{"user": {"501"}}}); err != nil || *served != "501" {
		t.Fatalf("with --user: err = %v, served %s", err, *served)
	}
}

// A server whose only account is root often has no sudo at all.
func TestRootNeverNeedsSudo(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	stubRoot(t, true, "")

	ran := filepath.Join(t.TempDir(), "ran")
	if err := asRootExe(sh, "-c", ": >"+ran); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatal("the command didn't run")
	}
	if err := asRootDo(sh, "-c", "exit 3"); !errors.Is(err, errReported) {
		t.Errorf("a failing command: err = %v, want it reported", err)
	}
	if err := asRootDo("masir-no-such-command"); err == nil || strings.Contains(err.Error(), "sudo") {
		t.Errorf("a missing command: err = %v, want no word about sudo", err)
	}
	if !canElevateSilently() {
		t.Error("root expects a password prompt")
	}

	stubRoot(t, false, "")
	if err := asRootDo(sh, "-c", "exit 0"); err == nil || !strings.Contains(err.Error(), "neither sudo nor doas is installed") {
		t.Errorf("a regular user without sudo: err = %v", err)
	}
}

func TestRootIsNotToldAboutSudo(t *testing.T) {
	stubRoot(t, true, "")
	said := []string{
		syncSelfCommand("/tmp/new/masir", "/usr/local/bin/masir"),
		strings.Join(explain("/etc/resolv.conf still points to it").cmds, " "),
	}
	for _, installed := range []bool{true, false} {
		old := serviceIsInstalled
		serviceIsInstalled = func() bool { return installed }
		for _, item := range daemonMenu(func(func(args) error) func() error { return nil }) {
			said = append(said, item.label+" "+item.hint)
		}
		serviceIsInstalled = old
	}
	for _, name := range []string{"enable", "disable", "label"} {
		cmd, _, err := rootCmd().Find([]string{"daemon", name})
		if err != nil {
			t.Fatal(err)
		}
		said = append(said, cmd.Short)
	}
	for _, s := range said {
		if strings.Contains(s, "sudo") || strings.Contains(s, "password") {
			t.Errorf("root reads %q", s)
		}
	}
}

// An app of one account can update a service that serves another, root for one.
func TestAHoldAsksTheDaemonOfTheService(t *testing.T) {
	old := startHold
	t.Cleanup(func() { startHold = old })
	var asked string
	startHold = func(_, user string) func() { asked = user; return func() {} }
	for _, tc := range []struct{ defined, given, want string }{
		{"0", "501", "0"}, {"501", "", "501"}, {"", "501", "501"},
	} {
		stubMachine(t, tc.defined, "")
		holdTraffic(tc.given)()
		if asked != tc.want {
			t.Errorf("service of %q, called for %q: asked %q, want %q", tc.defined, tc.given, asked, tc.want)
		}
	}
}
