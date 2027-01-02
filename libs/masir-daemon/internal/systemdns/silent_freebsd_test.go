package systemdns

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	helper "github.com/Gozargah/Masir/libs/masir-core/command"
)

// A resolvconf that waits on its lock for good is ended, and reported.
func TestAResolvconfThatNeverAnswersIsEnded(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "resolvconf"), []byte("#!/bin/sh\ntrap '' TERM INT HUP\nexec /bin/sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	limit := commandLimit
	t.Cleanup(func() { commandLimit = limit })
	commandLimit = time.Second

	done := make(chan [2]error, 1)
	go func() {
		_, err := command(context.Background(), "resolvconf", "-i")
		done <- [2]error{(&Manager{}).Leave("10.0.0.1"), err}
	}()
	select {
	case errs := <-done:
		for _, err := range errs {
			if !errors.Is(err, helper.ErrNoAnswer) {
				t.Errorf("err = %v", err)
			}
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for a resolvconf that never answers")
	}
}
