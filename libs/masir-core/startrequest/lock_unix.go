//go:build !windows

package startrequest

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// openFlags keep a daemon from waiting for the other end of a pipe somebody put there.
const openFlags = unix.O_NONBLOCK

// tryLock takes the lock on f, and reports false if another process has it.
func tryLock(f *os.File, exclusive bool) (bool, error) {
	how := unix.LOCK_SH
	if exclusive {
		how = unix.LOCK_EX
	}
	err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
