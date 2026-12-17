//go:build !windows

package geopack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func makeStage(base string) (string, error) { return os.MkdirTemp(base, ".geo-") }
func createResource(path string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
}

func createInstalledResource(path string, mode os.FileMode) (*os.File, error) {
	return createResource(path, mode)
}

// ensureInstalledDirectory creates and validates a service directory with the same
// guarantees as paths.EnsureRootDir: every existing component is walked without
// following symlinks, owned by the expected account, and not group/other writable.
// Missing components are created with mkdirat/openat relative to the validated
// parent handle, so a link planted in a race cannot redirect the walk.
func ensureInstalledDirectory(path string) error {
	if path == "" {
		return errors.New("service directory path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)
	expected := os.Geteuid()

	parent, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: "/", Err: err}
	}
	// Close whichever descriptor is current when returning: the loop replaces
	// parent with each opened child, so closing the initial value by argument
	// evaluation would leak the final child and double-close the root fd.
	defer func() { _ = unix.Close(parent) }()

	curPath := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(abs, string(filepath.Separator)), string(filepath.Separator))
	if len(parts) == 1 && parts[0] == "" {
		parts = nil // path is root
	}
	for i, part := range parts {
		nextPath := filepath.Join(curPath, part)
		created := false
		child, openErr := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil {
			if !errors.Is(openErr, unix.ENOENT) {
				return describeDirOpenError(nextPath, openErr)
			}
			if err := unix.Mkdirat(parent, part, 0o755); err != nil {
				if !errors.Is(err, unix.EEXIST) {
					return &os.PathError{Op: "mkdir", Path: nextPath, Err: err}
				}
			} else {
				created = true
			}
			child, openErr = unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if openErr != nil {
				return describeDirOpenError(nextPath, openErr)
			}
		}
		if created {
			// Narrow the umask on the opened handle, never by path.
			if err := unix.Fchmod(child, 0o755); err != nil {
				unix.Close(child)
				return &os.PathError{Op: "chmod", Path: nextPath, Err: err}
			}
		}
		var st unix.Stat_t
		if err := unix.Fstat(child, &st); err != nil {
			unix.Close(child)
			return &os.PathError{Op: "stat", Path: nextPath, Err: err}
		}
		owner := int(st.Uid)
		writable := st.Mode&0o022 != 0
		sticky := st.Mode&0o1000 != 0
		final := i == len(parts)-1
		if final {
			if owner != expected {
				unix.Close(child)
				return fmt.Errorf("%s isn't owned by uid %d", nextPath, expected)
			}
			if writable {
				unix.Close(child)
				return fmt.Errorf("%s is writable by others", nextPath)
			}
		} else {
			// System directories above a user's home or temporary directory are
			// owned by root, while the rest of the path belongs to the caller.
			// Sticky shared directories such as /tmp are fine as ancestors: nobody
			// else can remove or rename entries owned by us there.
			if owner != 0 && owner != expected {
				unix.Close(child)
				return fmt.Errorf("%s isn't owned by root or uid %d", nextPath, expected)
			}
			if writable && !sticky {
				unix.Close(child)
				return fmt.Errorf("%s is writable by others", nextPath)
			}
		}
		unix.Close(parent)
		parent = child
		curPath = nextPath
	}
	return nil
}

func describeDirOpenError(path string, err error) error {
	switch {
	case errors.Is(err, unix.ELOOP):
		return fmt.Errorf("%s is a symlink", path)
	case errors.Is(err, unix.ENOTDIR):
		return fmt.Errorf("%s is not a directory", path)
	default:
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
}
