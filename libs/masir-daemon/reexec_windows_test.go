//go:build windows

package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeReexecChild struct {
	exited chan error
	once   sync.Once
	killed atomic.Bool
}

func newFakeReexecChild() *fakeReexecChild {
	return &fakeReexecChild{exited: make(chan error, 1)}
}

func (c *fakeReexecChild) wait() error { return <-c.exited }

func (c *fakeReexecChild) exit(err error) {
	c.once.Do(func() { c.exited <- err })
}

func (c *fakeReexecChild) kill() error {
	c.killed.Store(true)
	c.exit(errors.New("killed"))
	return nil
}

func TestReexecWaitsForReady(t *testing.T) {
	child := newFakeReexecChild()
	var probes atomic.Int32
	deps := reexecDeps{
		start: func(string, []string) (reexecChild, error) { return child, nil },
		ready: func(context.Context) error {
			if probes.Add(1) < 3 {
				return errors.New("not yet")
			}
			return nil
		},
		timeout:  time.Second,
		interval: time.Millisecond,
	}
	if err := reexecWith(deps, "masir.exe", []string{"masir.exe", "daemon", "run"}); err != nil {
		t.Fatalf("reexecWith: %v", err)
	}
	if probes.Load() != 3 {
		t.Fatalf("probes = %d, want 3", probes.Load())
	}
	if child.killed.Load() {
		t.Fatal("ready child was killed")
	}
	child.exit(nil) // release the wait goroutine
}

func TestReexecReportsChildExitBeforeReady(t *testing.T) {
	child := newFakeReexecChild()
	child.exit(errors.New("exit status 1"))
	deps := reexecDeps{
		start:    func(string, []string) (reexecChild, error) { return child, nil },
		ready:    func(context.Context) error { return errors.New("pipe not ready") },
		timeout:  time.Second,
		interval: time.Millisecond,
	}
	err := reexecWith(deps, "masir.exe", []string{"masir.exe", "daemon", "run"})
	if err == nil || !strings.Contains(err.Error(), "exited before reporting ready") {
		t.Fatalf("err = %v, want child exit error", err)
	}
}

func TestReexecReportsStartFailure(t *testing.T) {
	startErr := errors.New("bad binary")
	deps := reexecDeps{
		start:    func(string, []string) (reexecChild, error) { return nil, startErr },
		ready:    func(context.Context) error { return nil },
		timeout:  time.Second,
		interval: time.Millisecond,
	}
	err := reexecWith(deps, "masir.exe", []string{"masir.exe"})
	if !errors.Is(err, startErr) {
		t.Fatalf("err = %v, want start failure", err)
	}
}

func TestReexecKillsUnreadyChildOnTimeout(t *testing.T) {
	child := newFakeReexecChild()
	deps := reexecDeps{
		start:    func(string, []string) (reexecChild, error) { return child, nil },
		ready:    func(context.Context) error { return errors.New("pipe not ready") },
		timeout:  10 * time.Millisecond,
		interval: time.Millisecond,
	}
	err := reexecWith(deps, "masir.exe", []string{"masir.exe"})
	if err == nil || !strings.Contains(err.Error(), "not ready within") {
		t.Fatalf("err = %v, want timeout error", err)
	}
	if !child.killed.Load() {
		t.Fatal("unready child was not killed")
	}
}
