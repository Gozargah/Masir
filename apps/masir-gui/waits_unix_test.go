//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/command"
)

// stuckProgram is a program that ignores being asked to end, and never ends by itself.
func stuckProgram(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntrap '' TERM INT HUP\nexec /bin/sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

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

// A service binary that doesn't say what definition it carries leaves that unknown.
func TestAnUnansweredServiceDefinitionIsUnknown(t *testing.T) {
	path, binary, limit, reconcile := unitPath, unitBinary, unitLimit, reconcileUpdatedService
	t.Cleanup(func() { unitPath, unitBinary, unitLimit, reconcileUpdatedService = path, binary, limit, reconcile })
	stuck := stuckProgram(t, "masir")
	unitPath = func() string { return filepath.Join(filepath.Dir(stuck), "definition") }
	unitBinary = func() string { return stuck }
	unitLimit = time.Second
	soon(t, func() {
		if stale, err := serviceDefinitionStale(); stale || !errors.Is(err, command.ErrNoAnswer) {
			t.Errorf("serviceDefinitionStale = %v, %v", stale, err)
		}
	})

	// The next look asks again, and stops asking once there is an answer.
	answers := []error{command.ErrNoAnswer, nil}
	asked := 0
	reconcileUpdatedService = func() error { asked++; return answers[asked-1] }
	a := newTestApp(ukServers())
	a.unitUnknown = true
	for range 3 {
		a.askAgainWhatWasUnknown()
	}
	if asked != 2 || a.unitUnknown || a.serviceBusy {
		t.Errorf("asked %d times, unknown %v, busy %v", asked, a.unitUnknown, a.serviceBusy)
	}
}
