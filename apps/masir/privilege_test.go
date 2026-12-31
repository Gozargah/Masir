//go:build !windows

package main

import (
	"errors"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A regular account's command run through sudo is root, with root's sockets and settings,
// while the person is the account behind sudo. It is refused with the command to run instead.
func TestSudoClientIsRefused(t *testing.T) {
	stubMachine(t, "", "")

	stubRoot(t, false, "")
	if err := rootRefusal("masir connect"); err != nil {
		t.Fatalf("a normal user was refused: %v", err)
	}

	stubRoot(t, true, "501")
	err := rootRefusal("masir connect")
	if err == nil {
		t.Fatal("a root client behind sudo ran connect")
	}
	var ue *userError
	if !errors.As(err, &ue) {
		t.Fatalf("refusal = %T, want the usual failure format", err)
	}
	if ue.advice.text != "Run it again without sudo:" || len(ue.advice.cmds) != 1 || ue.advice.cmds[0] != "masir connect" {
		t.Fatalf("advice = %+v, want the same command without sudo", ue.advice)
	}
}

// The internal commands are what a privileged masir exists to run: the daemon itself,
// the update helpers, and installing, removing, restarting or restoring the service.
func TestSudoMayRunTheDaemonAndServiceCommands(t *testing.T) {
	stubMachine(t, "", "")
	stubRoot(t, true, "501")

	for _, path := range []string{
		"masir daemon run",
		"masir daemon hold",
		"masir daemon sync-service",
		"masir daemon sync-self",
		"masir daemon import-desktop",
		"masir daemon unit",
		"masir daemon sync-unit",
		"masir daemon check",
		"masir daemon enable",
		"masir daemon disable",
		"masir daemon rollback",
		"masir daemon cleanup",
		"masir daemon restart",
		"masir desktop install-package",
	} {
		if err := rootRefusal(path); err != nil {
			t.Errorf("%s was refused: %v", path, err)
		}
	}
	for _, path := range []string{"masir", "masir daemon start", "masir daemon stop", "masir update", "masir use", "masir desktop fetch-package"} {
		if err := rootRefusal(path); err == nil {
			t.Errorf("%s was allowed as root", path)
		}
	}
}

// Restarting a session daemon through sudo is the same mistake as connecting. With a
// service installed, daemonRestart asks the service manager before it gets here.
func TestSudoCannotRestartASessionDaemon(t *testing.T) {
	stubMachine(t, "", "")
	for _, tc := range []struct {
		root    bool
		sudoUID string
		refused bool
	}{
		{root: false},
		{root: true, sudoUID: "501", refused: true},
		{root: true},
		{root: true, sudoUID: "0"},
	} {
		stubRoot(t, tc.root, tc.sudoUID)
		if err := rootRestartRefusal(); (err != nil) != tc.refused {
			t.Errorf("root=%v SUDO_UID=%q: err = %v, want refused=%v", tc.root, tc.sudoUID, err, tc.refused)
		}
	}
}

// The advice can be run as it is: with the file, the flags, and quotes where a shell needs
// them.
func TestRootRefusalRepeatsTheWholeCommand(t *testing.T) {
	stubMachine(t, "", "")
	stubRoot(t, true, "501")

	for _, command := range [][]string{{"apply", "setup.json"}, {"export"}} {
		_, diagnostic, code := runJSONCommand(t, &setupDaemon{}, command...)
		if code != 1 || !strings.Contains(diagnostic, "without sudo") {
			t.Errorf("%s: exit %d: %s", command, code, diagnostic)
		}
	}
	_, diagnostic, code := runJSONCommand(t, &setupDaemon{}, "apply", "my setup.json", "--dry-run", "--prune")
	if code != 1 || !strings.Contains(diagnostic, "masir apply 'my setup.json' --dry-run --prune") {
		t.Errorf("exit %d: %s", code, diagnostic)
	}
	_, diagnostic, _ = runJSONCommand(t, &setupDaemon{}, "sub", "add", "https://p.example/a?b=1&c=2")
	if !strings.Contains(diagnostic, "masir sub add 'https://p.example/a?b=1&c=2'") {
		t.Errorf("%s", diagnostic)
	}

	// To another account through su, the command is one argument, quotes and all.
	stubMachine(t, "4242", "")
	stubRoot(t, true, "")
	_, diagnostic, code = runJSONCommand(t, &setupDaemon{}, "apply", "my setup.json")
	if want := `su - user4242 -c 'masir apply '\''my setup.json'\'''`; code != 1 || !strings.Contains(diagnostic, want) {
		t.Errorf("exit %d, want %s: %s", code, want, diagnostic)
	}
}

// On a server whose only account is root, a setup is root's own.
func TestRootThatIsThePersonHasASetup(t *testing.T) {
	stubMachine(t, "0", "")
	stubRoot(t, true, "")
	if out, diagnostic, code := runSetup(t, &setupDaemon{res: someChanges()}); code != 0 || !strings.Contains(out, "The setup is in place") {
		t.Errorf("apply: exit %d, %s%s", code, out, diagnostic)
	}
	if out := exported(t, &setupDaemon{settings: &pb.Settings{}}); !strings.Contains(out, `"version": 1`) {
		t.Errorf("export: %s", out)
	}
}
