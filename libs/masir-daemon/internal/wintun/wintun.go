// Package wintun carries the Wintun driver that Xray's TUN loads on Windows, so masir
// ships as a single executable there too. Windows loads wintun.dll only from beside
// the executable (or System32), so a privileged daemon writes it there before TUN
// starts. The DLLs are the unmodified builds from wintun.net (see LICENSE.txt, which
// allows shipping them with software that uses only the Wintun API, as Xray does);
// scripts/update-wintun.sh refreshes them.
package wintun

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Name is the file Windows looks for.
const Name = "wintun.dll"

// maxDLLSize bounds reading an existing copy while validating it.
const maxDLLSize = 16 << 20

// ensureOps are the platform operations ensureWith uses. Windows supplies checks that
// the directory and files are protected from the served user; the defaults are
// portable filesystem operations used by non-Windows tests.
type ensureOps struct {
	validateDir  func(dir string) error
	readExisting func(path string) ([]byte, bool, error)
	createStaged func(dir string, data []byte) (string, error)
	rename       func(oldpath, newpath string) error
	remove       func(path string) error
}

// ensure writes data to dir/Name unless an identical file is already there. A
// different copy may be loaded by a running Xray, and Windows can't overwrite a loaded
// DLL but can rename it, so it's moved aside first.
func ensure(dir string, data []byte) error { return ensureWith(dir, data, portableOps()) }

func ensureWith(dir string, data []byte, ops ensureOps) error {
	if len(data) == 0 {
		return errors.New("this build carries no Wintun driver")
	}
	if ops.validateDir != nil {
		if err := ops.validateDir(dir); err != nil {
			return fmt.Errorf("unsafe wintun directory: %w", err)
		}
	}
	path := filepath.Join(dir, Name)
	have, exists, err := ops.readExisting(path)
	if err != nil {
		return err
	}
	if exists && bytes.Equal(have, data) {
		return nil
	}

	staged, err := ops.createStaged(dir, data)
	if err != nil {
		return fmt.Errorf("stage %s: %w", Name, err)
	}
	removeStaged := true
	defer func() {
		if removeStaged {
			_ = ops.remove(staged)
		}
	}()

	old := path + ".old"
	if exists {
		if err := ops.remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale %s: %w", filepath.Base(old), err)
		}
		if err := ops.rename(path, old); err != nil {
			return fmt.Errorf("move old %s aside: %w", Name, err)
		}
	}
	if err := ops.rename(staged, path); err != nil {
		if exists {
			_ = ops.rename(old, path)
		}
		return fmt.Errorf("install %s: %w", Name, err)
	}
	removeStaged = false

	// Re-open what we just installed and check its permissions and bytes. The
	// directory is protected, so this also catches a rename landing on an
	// unexpected object.
	got, ok, err := ops.readExisting(path)
	if err != nil || !ok || !bytes.Equal(got, data) {
		_ = ops.remove(path)
		if exists {
			_ = ops.rename(old, path)
		}
		if err != nil {
			return fmt.Errorf("verify %s: %w", Name, err)
		}
		if !ok {
			return fmt.Errorf("verify %s: file missing after rename", Name)
		}
		return fmt.Errorf("verify %s: content changed after rename", Name)
	}
	if exists {
		_ = ops.remove(old) // fails harmlessly while the old copy is still loaded
	}
	return nil
}

func portableOps() ensureOps {
	return ensureOps{
		validateDir:  defaultValidateDir,
		readExisting: defaultReadExisting,
		createStaged: defaultCreateStaged,
		rename:       os.Rename,
		remove:       os.Remove,
	}
}

func defaultValidateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a plain directory", dir)
	}
	return nil
}

func defaultReadExisting(path string) ([]byte, bool, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDLLSize+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxDLLSize {
		return nil, false, fmt.Errorf("%s is unexpectedly large", path)
	}
	return data, true, nil
}

func defaultCreateStaged(dir string, data []byte) (string, error) {
	var lastErr error
	for range 100 {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		path := filepath.Join(dir, Name+".new-"+hex.EncodeToString(random[:]))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			lastErr = err
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(path)
			return "", werr
		}
		return path, nil
	}
	return "", fmt.Errorf("could not create a unique staging file: %w", lastErr)
}
