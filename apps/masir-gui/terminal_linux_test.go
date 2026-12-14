//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestLinuxTerminalScript(t *testing.T) {
	help := linuxTerminalScript(onboardingCLICommand, "/home/my user/.local/bin", true)
	if !strings.Contains(help, `export PATH="$PATH":'/home/my user/.local/bin'; masir --help; exec "${SHELL:-sh}"`) {
		t.Fatalf("unexpected help script: %q", help)
	}
	logs := linuxTerminalScript(logFollowCommand, "/home/user/.local/bin", false)
	if strings.Contains(logs, "exec ") {
		t.Fatalf("long-lived log command should not exec shell after exit: %q", logs)
	}
	if !strings.HasSuffix(logs, logFollowCommand) {
		t.Fatalf("unexpected log script: %q", logs)
	}
	xfce := linuxTerminalArgs("xfce4-terminal", help)
	if len(xfce) != 4 || xfce[0] != "-x" || xfce[1] != "sh" || xfce[2] != "-c" || xfce[3] != help {
		t.Fatalf("unexpected xfce4-terminal args: %q", xfce)
	}
}
