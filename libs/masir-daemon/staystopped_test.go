package daemon

import (
	"context"
	"testing"
	"time"
)

// Under a supervisor that restarts after any exit the daemon waits for the signal it asked
// for: an exit before that is one the supervisor answers with a new daemon.
func TestStayStoppedWaitsForTheSupervisorsSignal(t *testing.T) {
	oldStop, oldTimeout := stopSelf, stopSelfTimeout
	t.Cleanup(func() { stopSelf, stopSelfTimeout = oldStop, oldTimeout })
	stopSelfTimeout = time.Minute

	ctx, signal := context.WithCancel(context.Background())
	stopSelf = func() bool {
		time.AfterFunc(100*time.Millisecond, signal)
		return true
	}
	stayStopped(ctx)
	if ctx.Err() == nil {
		t.Fatal("returned before the signal")
	}

	// Nothing supervises it, or a clean exit is enough: it doesn't wait.
	stopSelf = func() bool { return false }
	stayStopped(context.Background())

	// The signal never comes: it exits all the same.
	stopSelfTimeout = 50 * time.Millisecond
	stopSelf = func() bool { return true }
	stayStopped(context.Background())
}
