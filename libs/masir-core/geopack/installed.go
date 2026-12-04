package geopack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Gozargah/Masir/libs/masir-core/fileops"
)

const InstalledName = "installed-geo.json"
const activeCacheName = "active-geo"

// Managed compares with the last pair installed by Masir, never the next release.
// Legacy data without provenance, and a partially missing pair, are user-owned.
func Managed(dir string) (bool, error) {
	_, a := os.Lstat(filepath.Join(dir, names[0]))
	_, b := os.Lstat(filepath.Join(dir, names[1]))
	m, _, err := readRecord(dir, InstalledName)
	if err != nil {
		if os.IsNotExist(err) {
			return os.IsNotExist(a) && os.IsNotExist(b), nil
		}
		return false, err
	}
	return verifyDir(dir, m, nil), nil
}

// Record is called only after Masir installs a complete, verified pair.
func Record(dir string) error {
	m := manifest{Version: 1, Files: map[string]fileInfo{}}
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(f, MaxFileSize+1))
		f.Close()
		if err != nil {
			return err
		}
		if n <= 0 || n > MaxFileSize {
			return fmt.Errorf("invalid geo size: %s", name)
		}
		m.Files[name] = fileInfo{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeRecord(dir, InstalledName, b)
}

func writeRecord(dir, name string, data []byte) error {
	stage, err := makeStage(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	f, err := createResource(filepath.Join(stage, name), 0o600)
	if err != nil {
		return err
	}
	_, e := f.Write(data)
	if err := errors.Join(e, f.Close()); err != nil {
		return err
	}
	return fileops.Rename(filepath.Join(stage, name), filepath.Join(dir, name))
}

func rememberCache(base, dir string) error {
	return writeRecord(base, activeCacheName, []byte(filepath.Base(dir)))
}

// Keep the previously selected pair across bundle versions if it was changed.
// Scan legacy caches only when no pointer exists, preserving pre-migration edits.
// Also reports whether the active pointer already matches a valid destBase so
// Cached avoids hashing the pair twice or rewriting active-geo on a hit.
func inspectCache(base, destBase string, destData []byte) (custom string, activeMatchesCustom bool, activeIsDest bool, err error) {
	var candidates []string
	var activeName string
	f, err := os.Open(filepath.Join(base, activeCacheName))
	if err == nil {
		b, e := io.ReadAll(io.LimitReader(f, 65))
		f.Close()
		if e != nil {
			return "", false, false, e
		}
		s := string(b)
		if len(s) != 64 {
			return "", false, false, errors.New("invalid active geo cache")
		}
		if _, e := hex.DecodeString(s); e != nil {
			return "", false, false, errors.New("invalid active geo cache")
		}
		activeName = s
		candidates = []string{s}
	} else if !os.IsNotExist(err) {
		return "", false, false, err
	} else {
		entries, e := os.ReadDir(base)
		if e != nil {
			return "", false, false, e
		}
		for _, entry := range entries {
			s := entry.Name()
			if len(s) == 64 {
				if _, e := hex.DecodeString(s); e == nil {
					candidates = append(candidates, s)
				}
			}
		}
	}
	for _, name := range candidates {
		dir := filepath.Join(base, name)
		fi, e := os.Lstat(dir)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return "", false, false, e
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", false, false, errors.New("invalid geo cache directory")
		}
		m, rawMarker, e := readRecord(dir, CacheMarker)
		if e == nil && verifyDir(dir, m, nil) {
			if activeName != "" && name == destBase && bytes.Equal(rawMarker, destData) {
				activeIsDest = true
			}
			continue
		}
		if custom != "" {
			return "", false, false, errors.New("multiple modified geo caches; cannot safely choose a pair")
		}
		custom = dir
	}
	return custom, activeName != "" && custom != "" && filepath.Base(custom) == activeName, activeIsDest, nil
}
