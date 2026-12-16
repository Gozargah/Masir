package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
)

const (
	geoMarkerName = ".geo-update-pending"
	// Marker states. "preparing" means active files have not been touched yet;
	// "swap" means temps and backups are durable and active files may be mixed.
	geoMarkerPreparing = "preparing"
	geoMarkerSwap      = "swap"
)

type geoJournal struct {
	Version int    `json:"version"`
	State   string `json:"state"`
}

func geoLocalNames() []string { return []string{"geoip.dat", "geosite.dat"} }

func geoMarkerPath(assetDir string) string { return filepath.Join(assetDir, geoMarkerName) }

func writeGeoMarker(assetDir, state string) error {
	data, err := json.Marshal(geoJournal{Version: 1, State: state})
	if err != nil {
		return err
	}
	marker := geoMarkerPath(assetDir)
	tmp := marker + ".new"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := geopack.CreateInstalledFile(tmp, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := renameGeoFile(tmp, marker); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(assetDir)
}

// readGeoMarker reports whether a transaction marker exists and its state. A marker
// that can't be decoded is treated like a swap: recovery will keep a consistent active
// pair or restore the complete backups.
func readGeoMarker(assetDir string) (state string, exists bool, err error) {
	data, err := os.ReadFile(geoMarkerPath(assetDir))
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var j geoJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return geoMarkerSwap, true, nil
	}
	return j.State, true, nil
}

// stageGeoFile copies src to a temp file beside dst, preserving dst's owner and
// flushing the bytes before the later rename makes them visible at dst.
func stageGeoFile(src, dst string) error {
	tmp := dst + ".new"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := copyFileHashed(src, tmp, 0o644); err != nil {
		return err
	}
	preserveOwner(tmp, dst)
	if err := syncFile(tmp); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dst))
}

// backupGeoFile snapshots the current active file in dst+".old". The boolean reports
// whether a file existed, including an empty one.
func backupGeoFile(dst string) (bool, error) {
	backup := dst + ".old"
	fi, err := os.Stat(dst)
	if os.IsNotExist(err) {
		if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s isn't a regular file", filepath.Base(dst))
	}
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if _, err := copyFileHashed(dst, backup, 0o644); err != nil {
		return false, err
	}
	preserveOwner(backup, dst)
	if err := syncFile(backup); err != nil {
		return false, err
	}
	return true, nil
}

// cleanupGeoArtifacts removes stale transaction files. Backups are removed before the
// marker so a crash during cleanup leaves a marker that recovery can finish.
func cleanupGeoArtifacts(assetDir string, includeBackups bool) error {
	var result error
	remove := func(name string) {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			result = errors.Join(result, err)
		}
	}
	for _, name := range geoLocalNames() {
		remove(filepath.Join(assetDir, name) + ".new")
		if includeBackups {
			remove(filepath.Join(assetDir, name) + ".old")
		}
	}
	remove(filepath.Join(assetDir, geopack.InstalledName) + ".new")
	marker := geoMarkerPath(assetDir)
	remove(marker + ".new")
	remove(marker)
	if includeBackups {
		if err := syncDir(assetDir); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

// restoreGeoBackups restores the active pair from the .old snapshots. With
// removeMissing, a missing snapshot means the old pair had no such file (a swap
// transaction); without it (legacy state), only existing snapshots are restored.
func restoreGeoBackups(assetDir string, removeMissing bool) error {
	for _, name := range geoLocalNames() {
		dst := filepath.Join(assetDir, name)
		backup := dst + ".old"
		if _, err := os.Lstat(backup); err == nil {
			if err := replaceGeoFile(backup, dst); err != nil {
				return fmt.Errorf("restore %s: %w", name, err)
			}
		} else if os.IsNotExist(err) {
			if removeMissing {
				if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("restore %s: %w", name, err)
				}
			}
		} else {
			return err
		}
	}
	return syncDir(assetDir)
}

// RecoverGeo repairs an interrupted geo refresh on startup and removes stale temp and
// backup files. A committed active pair that matches its provenance is kept; an
// interrupted swap restores the previous pair from the .old backups. Calling it when
// there is nothing pending is harmless and idempotent.
func RecoverGeo(assetDir string) error {
	if assetDir == "" {
		return nil
	}
	if _, err := os.Lstat(assetDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	state, hasMarker, err := readGeoMarker(assetDir)
	if err != nil {
		return err
	}
	backupExists := false
	for _, name := range geoLocalNames() {
		if _, err := os.Lstat(filepath.Join(assetDir, name) + ".old"); err == nil {
			backupExists = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	switch {
	case hasMarker && state == geoMarkerPreparing:
		// The marker was published before any active file was touched. Discard the
		// unfinished preparation and leave the active pair exactly as it was.
		return cleanupGeoArtifacts(assetDir, true)
	case hasMarker:
		managed, err := geopack.Managed(assetDir)
		if err != nil {
			return err
		}
		if !managed {
			if err := restoreGeoBackups(assetDir, true); err != nil {
				return err
			}
		}
	case backupExists:
		// State left by the earlier in-place updater (no marker). Its backups were
		// complete renames, so restore them unless the active pair is already whole.
		managed, err := geopack.Managed(assetDir)
		if err != nil {
			return err
		}
		bothActiveMissing := true
		for _, name := range geoLocalNames() {
			if _, err := os.Lstat(filepath.Join(assetDir, name)); err == nil {
				bothActiveMissing = false
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if !managed || bothActiveMissing {
			if err := restoreGeoBackups(assetDir, false); err != nil {
				return err
			}
		}
	}
	return cleanupGeoArtifacts(assetDir, true)
}
