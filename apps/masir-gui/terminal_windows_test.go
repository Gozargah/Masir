//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenFileUsesShellExecuteForLeadingDashPath(t *testing.T) {
	var gotFile, gotArgs, gotVerb string
	old := shellExecute
	shellExecute = func(hwnd windows.Handle, verb, file, args, cwd *uint16, show int32) error {
		if hwnd != 0 || cwd != nil || show != windows.SW_SHOWNORMAL {
			t.Errorf("unexpected shell execute arguments: hwnd=%d cwd=%v show=%d", hwnd, cwd, show)
		}
		if verb != nil {
			gotVerb = windows.UTF16PtrToString(verb)
		}
		if file != nil {
			gotFile = windows.UTF16PtrToString(file)
		}
		if args != nil {
			gotArgs = windows.UTF16PtrToString(args)
		}
		return nil
	}
	t.Cleanup(func() { shellExecute = old })

	path := `-dash config & "quoted".json`
	if err := openFile(path); err != nil {
		t.Fatal(err)
	}
	if gotFile != path {
		t.Fatalf("ShellExecute file = %q, want %q", gotFile, path)
	}
	if gotArgs != "" || gotVerb != "" {
		t.Fatalf("ShellExecute args = %q, verb = %q; want none", gotArgs, gotVerb)
	}
}

func TestOpenFileReportsShellExecuteError(t *testing.T) {
	old := shellExecute
	wantErr := errors.New("no handler")
	shellExecute = func(windows.Handle, *uint16, *uint16, *uint16, *uint16, int32) error {
		return wantErr
	}
	t.Cleanup(func() { shellExecute = old })
	if err := openFile("config.json"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want wrapped ShellExecute error", err)
	}
	if err := openFile(""); err == nil {
		t.Fatal("expected empty path to be rejected")
	}
}

func TestTerminalCommandAvoidsCmdExe(t *testing.T) {
	cmd := `masir logs --follow`
	c, err := terminalCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(c.Path), "cmd.exe") {
		t.Fatalf("terminal started through cmd.exe: %q", c.Path)
	}
	wantArgs := []string{"powershell.exe", "-NoExit", "-Command", cmd}
	if len(c.Args) != len(wantArgs) {
		t.Fatalf("args = %q, want %q", c.Args, wantArgs)
	}
	for i := range wantArgs {
		if c.Args[i] != wantArgs[i] {
			t.Fatalf("args = %q, want %q", c.Args, wantArgs)
		}
	}
	if c.SysProcAttr == nil || c.SysProcAttr.CreationFlags&windows.CREATE_NEW_CONSOLE == 0 {
		t.Fatal("terminal command must create its own console")
	}
	if _, err := terminalCommand(""); err == nil {
		t.Fatal("expected empty terminal command to be rejected")
	}
}
