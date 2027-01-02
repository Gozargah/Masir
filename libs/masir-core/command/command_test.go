//go:build !windows

package command

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubborn is a command that ignores the request to leave, and starts another that does.
const stubborn = `trap "" TERM INT HUP; sleep 30 & echo $! >"$1"; echo begun; wait`

// within fails the test when fn doesn't return, as a command without a limit doesn't.
func within(t *testing.T, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still waiting after %s", d)
	}
}

func short(t *testing.T) {
	t.Helper()
	grace, reap := endGrace, reapWait
	endGrace, reapWait = 100*time.Millisecond, time.Second
	t.Cleanup(func() { endGrace, reapWait = grace, reap })
}

func gone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the command didn't get as far as starting its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("process %d, which the command started, is still there", pid)
		}
	}
}

func TestLimitEndsACommandThatIgnoresItsSignal(t *testing.T) {
	short(t)
	child := filepath.Join(t.TempDir(), "child")
	within(t, 10*time.Second, func() {
		out, err := CombinedOutput(context.Background(), 500*time.Millisecond, exec.Command("sh", "-c", stubborn, "sh", child))
		if !errors.Is(err, ErrNoAnswer) {
			t.Errorf("err = %v, want ErrNoAnswer", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Error("a limit must not read as a request that timed out")
		}
		if strings.TrimSpace(string(out)) != "begun" {
			t.Errorf("output = %q, want what was written before the limit", out)
		}
	})
	gone(t, child)
}

func TestCancelEndsACommandWithItsChildren(t *testing.T) {
	short(t)
	child := filepath.Join(t.TempDir(), "child")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for range 500 {
			if b, err := os.ReadFile(child); err == nil && len(b) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	within(t, 10*time.Second, func() {
		if err := Run(ctx, time.Minute, exec.Command("sh", "-c", stubborn, "sh", child)); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	gone(t, child)
}

// A command that ends well isn't held up by what it left running with its pipes.
func TestWhatACommandLeavesRunningDoesNotHoldItUp(t *testing.T) {
	child := filepath.Join(t.TempDir(), "child")
	within(t, 10*time.Second, func() {
		out, err := Output(context.Background(), time.Minute, exec.Command("sh", "-c", `sleep 30 & echo $! >"$1"; echo done`, "sh", child))
		if err != nil || strings.TrimSpace(string(out)) != "done" {
			t.Errorf("out = %q, err = %v", out, err)
		}
	})
	if raw, err := os.ReadFile(child); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func TestAnswersAreAsExecGivesThem(t *testing.T) {
	out, err := Output(context.Background(), time.Minute, exec.Command("sh", "-c", "echo out; echo why >&2; exit 3"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || string(exit.Stderr) != "why\n" || string(out) != "out\n" {
		t.Fatalf("out = %q, err = %#v", out, err)
	}
	both, err := CombinedOutput(context.Background(), time.Minute, exec.Command("sh", "-c", "echo out; echo why >&2"))
	if err != nil || string(both) != "out\nwhy\n" {
		t.Fatalf("out = %q, err = %v", both, err)
	}
	if err := Run(context.Background(), time.Minute, exec.Command("/nonexistent/masir-test")); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("a command that can't start: %v", err)
	}
}
