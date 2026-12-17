//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestStartReapedReapsChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command("sh", "-c", `echo $$ > "$1"; exit 0`, "sh", pidFile)
	if err := startReaped(cmd); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var pid int
	for {
		b, err := os.ReadFile(pidFile)
		if err == nil {
			pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatalf("bad pid %q: %v", b, err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper did not write its pid")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stat := fmt.Sprintf("/proc/%d/stat", pid)
	for {
		b, err := os.ReadFile(stat)
		if errors.Is(err, os.ErrNotExist) {
			return // reaped
		}
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(b))
		if len(fields) > 2 && fields[2] == "Z" {
			if time.Now().After(deadline) {
				t.Fatalf("child %d left zombie: %s", pid, b)
			}
		} else if time.Now().After(deadline) {
			// Still waiting for the scheduler to run the Wait goroutine.
			t.Fatalf("child %d still present: %s", pid, b)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOpenFileHandlesLeadingDashPath(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "arg")
	script := filepath.Join(dir, "xdg-open")
	quoted := "'" + strings.ReplaceAll(out, "'", `'\''`) + "'"
	body := "#!/bin/sh\nprintf '%s' \"$1\" > " + quoted + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := openFile("-dash-config.json"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := os.ReadFile(out)
		if err == nil {
			if string(b) != "-dash-config.json" {
				t.Fatalf("xdg-open argv was %q, want path unchanged", b)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("xdg-open did not run: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
