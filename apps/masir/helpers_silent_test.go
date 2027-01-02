//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/command"
)

// soon fails the test when call is still waiting long after its limit.
func soon(t *testing.T, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for a program that never answers")
	}
}

// A `sudo -n true` that hangs, as one does while DNS is down, counts as "it will ask".
func TestASlowSudoDoesNotCountAsSilent(t *testing.T) {
	stubRoot(t, false, "")
	tools(t, map[string]string{"sudo": "#!/bin/sh\nexec /bin/sleep 20\n"})
	limit, answer := silentElevationLimit, sudoAnswer
	t.Cleanup(func() { silentElevationLimit, sudoAnswer = limit, answer })
	silentElevationLimit = 200 * time.Millisecond
	sudoAnswer.slow = false
	soon(t, func() {
		if canElevateSilently() {
			t.Error("a sudo that didn't answer was taken to ask nothing")
		}
	})
	if !sudoAnswer.slow {
		t.Error("the slow sudo would be asked again")
	}
}

// A service binary that hangs says nothing about whether the definition is current.
func TestAServiceBinaryThatNeverAnswersIsNotCurrent(t *testing.T) {
	dir := t.TempDir()
	stuck := filepath.Join(dir, "masir")
	pidFile := filepath.Join(dir, "pid")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\ntrap '' TERM INT HUP\necho $$ >'"+pidFile+"'\nexec /bin/sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	installed, definition, binary, limit := serviceIsInstalled, serviceDefinitionPathFn, serviceBinaryPath, unitLimit
	t.Cleanup(func() {
		serviceIsInstalled, serviceDefinitionPathFn, serviceBinaryPath, unitLimit = installed, definition, binary, limit
	})
	serviceIsInstalled = func() bool { return true }
	serviceDefinitionPathFn = func() string { return filepath.Join(dir, "definition") }
	serviceBinaryPath = func() string { return stuck }
	unitLimit = 2 * time.Second
	soon(t, func() {
		if stale, err := serviceUnitIsStale("501"); stale || !errors.Is(err, command.ErrNoAnswer) {
			t.Errorf("serviceUnitIsStale = %v, %v", stale, err)
		}
		if err := reconcileServiceUnit(); !errors.Is(err, command.ErrNoAnswer) {
			t.Errorf("reconcileServiceUnit = %v", err)
		}
	})
	gone(t, pidFile)
}

// gone fails the test when the process whose pid is in file is still there.
func gone(t *testing.T, file string) {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the program never ran: %v", err)
	}
	if err := processEnded(string(text)); err != nil {
		t.Error(err)
	}
}

// processEnded is an error while the process with this pid is still there.
func processEnded(text string) error {
	pid, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		return err
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("process %d is still there: %v", pid, err)
	}
	return nil
}
