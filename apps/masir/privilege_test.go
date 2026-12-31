//go:build !windows

package main

import (
	"errors"
	"testing"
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
