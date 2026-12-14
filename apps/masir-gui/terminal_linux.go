//go:build linux

package main

import (
	"errors"
	"os/exec"
	"strings"
)

// errNoTerminal is returned when no terminal emulator is installed.
var errNoTerminal = errors.New("no terminal emulator found")

// linuxTerminalScript ensures the user's local CLI link directory is on PATH
// (a GUI session may have started before shell configs added ~/.local/bin) and
// keeps one-shot commands such as "masir --help" open after they finish.
func linuxTerminalScript(cmd, binDir string, keepOpen bool) string {
	var b strings.Builder
	if binDir != "" {
		b.WriteString(`export PATH="$PATH":`)
		b.WriteString(shellQuote(binDir))
		b.WriteString("; ")
	}
	b.WriteString(cmd)
	if keepOpen {
		b.WriteString(`; exec "${SHELL:-sh}"`)
	}
	return b.String()
}

func linuxTerminalArgs(bin, script string) []string {
	switch bin {
	case "gnome-terminal":
		return []string{"--", "sh", "-c", script}
	case "xfce4-terminal":
		// -x takes the command argv directly instead of re-splitting a string.
		return []string{"-x", "sh", "-c", script}
	default:
		return []string{"-e", "sh", "-c", script}
	}
}

// openTerminalCommand opens the first terminal emulator it finds and runs cmd in it.
func openTerminalCommand(cmd string) error {
	binDir, _ := cliBinDir()
	script := linuxTerminalScript(cmd, binDir, cmd == onboardingCLICommand)
	for _, bin := range []string{
		"x-terminal-emulator",
		"gnome-terminal",
		"konsole",
		"xfce4-terminal",
		"xterm",
	} {
		if _, err := exec.LookPath(bin); err == nil {
			return exec.Command(bin, linuxTerminalArgs(bin, script)...).Start()
		}
	}
	return errNoTerminal
}

// openFile opens path with the user's default application.
func openFile(path string) error {
	if _, err := exec.LookPath("xdg-open"); err != nil {
		return errNoOpener
	}
	return exec.Command("xdg-open", path).Start()
}

// errNoOpener is returned when nothing on the system can open a file.
var errNoOpener = errors.New("no xdg-open found")
