//go:build darwin

package main

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/Gozargah/Masir/libs/masir-core/command"
)

// openTerminalCommand opens Terminal and runs cmd in it, in a new window. It has no limit of
// ours: the first time, macOS asks the person whether Masir may control Terminal, and the
// script waits for that answer (AppleScript gives up after two minutes by itself).
func openTerminalCommand(cmd string) error {
	script := fmt.Sprintf(`tell application "Terminal" to do script %q
tell application "Terminal" to activate`, cmd)
	if err := exec.Command("osascript", "-e", script).Run(); err != nil {
		return fmt.Errorf("osascript: %w", err)
	}
	return nil
}

// openFile opens path with the user's default application.
func openFile(path string) error { return open(path) }

// open hands a file or an address to the system, which asks nobody anything.
func open(what string) error {
	if err := command.Run(context.Background(), openLimit, exec.Command("open", what)); err != nil {
		return fmt.Errorf("couldn't open it: %w", err)
	}
	return nil
}
