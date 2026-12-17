package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const (
	reexecReadyTimeout  = 30 * time.Second
	reexecProbeInterval = 100 * time.Millisecond
)

type reexecChild interface {
	wait() error
	kill() error
}

type execChild struct {
	cmd *exec.Cmd
}

func (c *execChild) wait() error { return c.cmd.Wait() }
func (c *execChild) kill() error { return c.cmd.Process.Kill() }

type reexecDeps struct {
	start    func(path string, args []string) (reexecChild, error)
	ready    func(context.Context) error
	timeout  time.Duration
	interval time.Duration
}

// reexec starts the binary at path with this process's arguments, waits for the
// replacement to finish boot and serve the daemon pipe, and only then exits this
// process. If the replacement cannot start or never becomes ready, this process
// returns the error instead of silently exiting 0.
func reexec(path string, args []string) error {
	if err := reexecWith(realReexecDeps(), path, args); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

func realReexecDeps() reexecDeps {
	return reexecDeps{
		start:    startWindowsReplacement,
		ready:    probeWindowsDaemonReady,
		timeout:  reexecReadyTimeout,
		interval: reexecProbeInterval,
	}
}

func startWindowsReplacement(path string, args []string) (reexecChild, error) {
	if len(args) == 0 {
		return nil, errors.New("replacement has no argv")
	}
	cmd := exec.Command(path, args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if dir, err := os.Getwd(); err == nil {
		cmd.Dir = dir
	} else {
		cmd.Dir = filepath.Dir(path)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execChild{cmd: cmd}, nil
}

// probeWindowsDaemonReady reports whether the daemon's gRPC health endpoint answers
// SERVING on the Windows daemon pipe. The old process stopped serving before calling
// reexec, so a successful check belongs to the replacement.
func probeWindowsDaemonReady(ctx context.Context) error {
	attempt, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, _, err := client.DialSocket(paths.SocketPathIn(""))
	if err != nil {
		return err
	}
	defer conn.Close()
	resp, err := healthpb.NewHealthClient(conn).Check(attempt, &healthpb.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if resp.Status != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("replacement health is %s", resp.Status)
	}
	return nil
}

func reexecWith(deps reexecDeps, path string, args []string) error {
	timeout := deps.timeout
	if timeout <= 0 {
		timeout = reexecReadyTimeout
	}
	interval := deps.interval
	if interval <= 0 {
		interval = reexecProbeInterval
	}
	child, err := deps.start(path, args)
	if err != nil {
		return fmt.Errorf("start replacement: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.wait() }()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastErr error
	for {
		if err := deps.ready(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case err := <-exited:
			if err != nil {
				return fmt.Errorf("replacement exited before reporting ready: %w", err)
			}
			return errors.New("replacement exited before reporting ready")
		case <-ctx.Done():
			_ = child.kill()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
			}
			if lastErr != nil {
				return fmt.Errorf("replacement not ready within %s: %w", timeout, lastErr)
			}
			return fmt.Errorf("replacement not ready within %s: %w", timeout, ctx.Err())
		case <-ticker.C:
		}
	}
}
