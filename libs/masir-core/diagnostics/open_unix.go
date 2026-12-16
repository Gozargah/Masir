//go:build !windows

package diagnostics

import (
	"os"

	"golang.org/x/sys/unix"
)

// openNoFollow opens the final path component without following a symlink, so a
// sibling lock/log link cannot redirect writes or reads outside the log directory.
func openNoFollow(path string, flags int, perm uint32) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, perm)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openDiagnosticLock(path string) (*os.File, error) {
	f, err := openNoFollow(path, unix.O_CREAT|unix.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := requireRegularFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func openDiagnosticRead(path string) (*os.File, error) {
	f, err := openNoFollow(path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := requireRegularFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func openDiagnosticAppend(path string) (*os.File, error) {
	f, err := openNoFollow(path, unix.O_CREAT|unix.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := requireRegularFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
