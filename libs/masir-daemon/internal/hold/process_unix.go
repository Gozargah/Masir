//go:build !windows

package hold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// lockDir and lockOwner are replaced in tests.
var (
	lockDir   = paths.PrivilegedRunDir
	lockOwner = 0
)

func lockPath() string { return filepath.Join(lockDir, "hold.lock") }

// detached keeps the hold out of the daemon's process group, which launchd ends with it.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func terminate(p *os.Process) { _ = p.Signal(syscall.SIGTERM) }

// lock marks that traffic is held, for Active. The system drops it with the process. A
// hold that is just ending gets a moment to do so.
func lock(ctx context.Context) (func(), error) {
	if err := paths.EnsureRootDir(lockDir, lockOwner, 0o755); err != nil {
		return nil, err
	}
	fd, err := unix.Open(lockPath(), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "hold-lock")
	deadline := time.Now().Add(time.Second)
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) || ctx.Err() != nil {
			f.Close()
			return nil, fmt.Errorf("traffic is already held: %w", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	}
	return func() { _ = f.Close() }, nil
}

// Active reports whether traffic is held right now. Then the daemon that stops leaves the
// system's DNS pointing at itself, and the one that starts takes that over: the resolver
// of the local network is outside the hold's routes, so names would leak there.
func Active() bool {
	f, err := os.Open(lockPath())
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK)
}

// Wait returns once traffic isn't held anymore, or ctx ends.
func Wait(ctx context.Context) {
	pid := 0
	if f, err := os.Open(lockPath()); err == nil {
		raw, _ := io.ReadAll(io.LimitReader(f, 16))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		f.Close()
	}
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for Active() {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
	if pid <= 1 {
		return
	}
	// After an update this process is the one that started the hold, with a new program in
	// it that knows nothing of its children. If it isn't, this does nothing.
	for range 20 {
		if got, err := unix.Wait4(pid, nil, unix.WNOHANG, nil); err != nil || got == pid {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
