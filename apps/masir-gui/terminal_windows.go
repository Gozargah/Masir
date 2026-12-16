//go:build windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// startReaped starts cmd and waits for it in the background so its process handle
// and child state are reaped instead of accumulating until garbage collection.
func startReaped(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// terminalCommand builds PowerShell's command for a new console window. Passing the
// command as one argv element avoids cmd.exe metacharacter parsing and option injection.
func terminalCommand(cmd string) (*exec.Cmd, error) {
	if cmd == "" {
		return nil, errors.New("empty terminal command")
	}
	c := exec.Command("powershell.exe", "-NoExit", "-Command", cmd)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
	return c, nil
}

// openTerminalCommand opens PowerShell and runs cmd in it, leaving the window open.
func openTerminalCommand(cmd string) error {
	c, err := terminalCommand(cmd)
	if err != nil {
		return err
	}
	return startReaped(c)
}

// shellExecute opens a path with its registered Windows handler. Using the shell API
// directly avoids cmd.exe /c start argument quoting and leading-dash option injection.
var shellExecute = windows.ShellExecute

// openFile opens path with the user's default application.
func openFile(path string) error {
	if path == "" {
		return errors.New("empty path to open")
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := shellExecute(0, nil, p, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("ShellExecute: %w", err)
	}
	return nil
}
