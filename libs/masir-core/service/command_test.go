//go:build !windows

package service

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestACommandTheServiceManagerNeverAnswersFails(t *testing.T) {
	old := CommandLimit
	t.Cleanup(func() { CommandLimit = old })
	CommandLimit = 3 * time.Second

	// A stand-in that ignores being asked to end.
	stuck := filepath.Join(t.TempDir(), "manager")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\ntrap '' TERM INT HUP\necho working >&2\n/bin/sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var said strings.Builder
	go func() { done <- Run(context.Background(), io.Discard, &said, stuck, "start", "masir") }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("Run = %v, want %v", err, ErrNoAnswer)
		}
		if !strings.Contains(said.String(), "working") {
			t.Fatalf("what the command had said was lost: %q", said.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run is still waiting for a command that never ends")
	}
}
