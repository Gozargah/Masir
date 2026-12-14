package invitation

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCLIRequiresThreeWinsAndVerifiedConnection(t *testing.T) {
	for _, verifiedAt := range []int{1, 3, 5} {
		dir := t.TempDir()
		now := time.Now()
		for n := 1; n <= 6; n++ {
			got := CLIWin(dir, now, n == verifiedAt)
			if got != (n == max(3, verifiedAt)) {
				t.Fatalf("verified at %d, win %d: showed=%v", verifiedAt, n, got)
			}
		}
	}
}

func TestSharedLimitAndCooldown(t *testing.T) {
	now := time.Now()
	for _, cliFirst := range []bool{true, false} {
		dir := t.TempDir()
		var desktop History
		if CLIWin(dir, now, true) || CLIWin(dir, now, false) {
			t.Fatal("early CLI invitation")
		}
		cli := func(at time.Time) bool { return CLIWin(dir, at, false) }
		gui := func(at time.Time) bool { return desktop.ClaimDesktop(dir, at) }
		first, second := gui, cli
		if cliFirst {
			first, second = cli, gui
		}
		if !first(now) || second(now.Add(7*24*time.Hour-time.Second)) || !second(now.Add(7*24*time.Hour)) {
			t.Fatalf("wrong timing, CLI first=%v", cliFirst)
		}
		desktop.Sync(dir)
		later := now.Add(60 * 24 * time.Hour)
		if cli(later) || gui(later) {
			t.Fatal("offered more than twice")
		}
	}
}

func TestDesktopRetiresCLI(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	History{Starred: true}.Sync(dir)
	var stale History
	for i := 0; i < 5; i++ {
		if CLIWin(dir, now, true) || stale.ClaimDesktop(dir, now) {
			t.Fatal("offered after GitHub opened")
		}
	}
}

func TestConcurrentOffers(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	CLIWin(dir, now, true)
	CLIWin(dir, now, false)
	var offers atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			var desktop History
			if i%2 == 0 && desktop.ClaimDesktop(dir, now) || i%2 == 1 && CLIWin(dir, now, false) {
				offers.Add(1)
			}
		})
	}
	wg.Wait()
	if offers.Load() != 1 {
		t.Fatalf("concurrent offers = %d", offers.Load())
	}
}

func TestUnreadableHistoryStaysQuiet(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "github-invitation.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	var h History
	if h.ClaimDesktop(dir, time.Now()) || CLIWin(dir, time.Now(), true) {
		t.Fatal("offered with broken state")
	}
	if data, _ := os.ReadFile(path); string(data) != "{" {
		t.Fatal("overwrote broken file")
	}
}

func TestSyncReportsContention(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "github-invitation.json.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if !tryLock(lock) {
		lock.Close()
		t.Fatal("could not acquire test lock")
	}
	if (History{Starred: true}).Sync(dir) {
		lock.Close()
		t.Fatal("Sync reported success while lock was held")
	}
	lock.Close()

	if !(History{Starred: true}).Sync(dir) {
		t.Fatal("Sync failed after lock was released")
	}
	if CLIWin(dir, time.Now(), true) {
		t.Fatal("CLI offered after retirement sync succeeded")
	}
}

func TestCLIRecordWinAccumulatesWithoutClaiming(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if CLIWin(dir, now, true) || CLIWin(dir, now, false) {
		t.Fatal("early offer")
	}
	CLIRecordWin(dir, false)
	// Still unoffered, so the next healthy CLIWin claims the first offer.
	if !CLIWin(dir, now, false) {
		t.Fatal("expected offer after CLIRecordWin did not consume it")
	}
}
