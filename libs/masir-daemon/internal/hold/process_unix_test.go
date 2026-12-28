//go:build !windows

package hold

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestActiveFollowsTheLock(t *testing.T) {
	oldDir, oldOwner := lockDir, lockOwner
	defer func() { lockDir, lockOwner = oldDir, oldOwner }()
	lockDir, lockOwner = t.TempDir(), os.Getuid()
	if err := os.Chmod(lockDir, 0o755); err != nil { // the umask may leave it to the group
		t.Fatal(err)
	}

	if Active() {
		t.Fatal("held without a lock file")
	}
	unlock, err := lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !Active() {
		t.Fatal("the lock doesn't show")
	}
	if _, err := lock(t.Context()); err == nil {
		t.Fatal("two holds at once")
	}
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	Wait(short) // must give up with its context
	if !Active() {
		t.Fatal("Wait ended the hold")
	}
	time.AfterFunc(200*time.Millisecond, unlock)
	began := time.Now()
	Wait(t.Context())
	if Active() || time.Since(began) < 150*time.Millisecond {
		t.Fatal("Wait didn't wait for the end")
	}
	// The file of an ended hold means nothing, and the next hold can take it.
	unlock, err = lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
