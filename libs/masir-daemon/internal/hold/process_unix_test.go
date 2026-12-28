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

func TestOnlyOneTakesCareOfTheDNS(t *testing.T) {
	oldDir, oldOwner := lockDir, lockOwner
	defer func() { lockDir, lockOwner = oldDir, oldOwner }()
	lockDir, lockOwner = t.TempDir(), os.Getuid()

	release := Claim(t.Context())
	if _, ok := tryClaim(); ok {
		t.Fatal("the end of a hold could undo what a daemon set up")
	}
	if Active() {
		t.Fatal("a claim is not a hold")
	}
	release()
	end, ok := tryClaim()
	if !ok {
		t.Fatal("the claim outlives its daemon")
	}
	time.AfterFunc(200*time.Millisecond, end)
	began := time.Now()
	release = Claim(t.Context())
	defer release()
	if time.Since(began) < 150*time.Millisecond {
		t.Fatal("a daemon started while the DNS was being restored")
	}
}
