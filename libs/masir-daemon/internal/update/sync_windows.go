//go:build windows

package update

import (
	"errors"
	"os"
)

// syncFile flushes a file's contents before it is renamed into place.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// syncDir is a no-op on Windows: directory handles cannot be flushed this way, and
// the file itself was flushed before the atomic replacement.
func syncDir(string) error { return nil }
