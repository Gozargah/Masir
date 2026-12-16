package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
)

// releaseGeoPairMatches reports whether the active geo files already equal the
// incoming staged pair. This recognizes a retried install that crashed after copying
// the files but before recording their provenance.
func releaseGeoPairMatches(assets, staged string) bool {
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if !filesEqual(filepath.Join(assets, name), filepath.Join(staged, name)) {
			return false
		}
	}
	return true
}

type releaseGeoMetadata struct {
	Version int `json:"version"`
	Files   map[string]struct {
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"files"`
}

// releaseGeoResume reports whether the active geo files hold a partial or complete
// copy of the incoming release pair that was interrupted before provenance was
// recorded. A partial copy has at least one active .dat equal to the staged file;
// any other active .dat must still match the previous managed provenance (or be
// absent on a first install). Unrelated custom files are never treated as a resume.
func releaseGeoResume(assets, staged string) (bool, error) {
	names := []string{"geoip.dat", "geosite.dat"}
	matched := 0
	for _, name := range names {
		active := filepath.Join(assets, name)
		if _, err := os.Lstat(active); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if filesEqual(active, filepath.Join(staged, name)) {
			matched++
		}
	}
	if matched == 0 {
		return false, nil
	}
	if matched == len(names) {
		return true, nil
	}
	data, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName))
	if os.IsNotExist(err) {
		// Before the first managed install there is no provenance: only a lone
		// release file with the other one absent can be a partial install.
		for _, name := range names {
			active := filepath.Join(assets, name)
			if _, err := os.Lstat(active); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return false, err
			}
			if !filesEqual(active, filepath.Join(staged, name)) {
				return false, nil
			}
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var meta releaseGeoMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return false, nil
	}
	for _, name := range names {
		active := filepath.Join(assets, name)
		if _, err := os.Lstat(active); os.IsNotExist(err) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if filesEqual(active, filepath.Join(staged, name)) {
			continue
		}
		rec, ok := meta.Files[name]
		if !ok || rec.SHA256 == "" {
			return false, nil
		}
		got, err := fileSHA256(active)
		if err != nil {
			return false, err
		}
		if got != rec.SHA256 {
			return false, nil
		}
	}
	return true, nil
}

// installReleaseGeo keeps the previous pair for `masir daemon rollback`. Prepare
// every backup before replacing either file. The returned rollback also handles
// first installs, where there was no previous data.
func installReleaseGeo(staged, assets string, preserve ...bool) (func() error, error) {
	if err := os.MkdirAll(assets, 0o755); err != nil {
		return nil, err
	}
	keep := len(preserve) > 0 && preserve[0]
	if !keep {
		if err := geopack.Record(staged); err != nil {
			return nil, err
		}
	}
	names := []string{"geoip.dat", "geosite.dat", geopack.InstalledName}
	// A retried desktop/combined install can find the active pair already equal to the
	// signed release (crash after copying geo, or after metadata, before the binary) or
	// partway through the geo pair (crash after one file). Both keep the existing
	// rollback pair and finish the release files/provenance instead of backing up the
	// partial active files over the real previous one.
	resuming := false
	if !keep {
		managed, err := geopack.Managed(assets)
		if err != nil {
			return nil, err
		}
		if managed {
			resuming = releaseGeoPairMatches(assets, staged)
		} else {
			resuming, err = releaseGeoResume(assets, staged)
			if err != nil {
				return nil, err
			}
		}
	}
	existed := map[string]bool{}
	// Keep the older rollback pair intact until this update has succeeded. Failed
	// attempts must not pair an older binary backup with newer geo backups.
	backupDir := filepath.Join(staged, "previous-geo")
	if err := os.RemoveAll(backupDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return nil, err
	}
	previous := map[string]bool{}
	for _, name := range names {
		dst := filepath.Join(assets, name)
		for _, suffix := range []string{"", ".previous"} {
			if _, err := os.Stat(dst + suffix); err == nil {
				if suffix == "" {
					existed[name] = true
				} else {
					previous[name] = true
				}
				if err := copyFile(dst+suffix, filepath.Join(backupDir, name+suffix), 0o644); err != nil {
					return nil, err
				}
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	var changed []string
	previousChanged := !resuming
	rollback := func() error {
		var result error
		for _, name := range changed {
			dst := filepath.Join(assets, name)
			var err error
			if existed[name] {
				err = replaceGeoFile(filepath.Join(backupDir, name), dst)
			} else {
				err = os.Remove(dst)
			}
			if err != nil && !os.IsNotExist(err) {
				result = errors.Join(result, fmt.Errorf("restore %s: %w", name, err))
			}
		}
		if previousChanged {
			for _, name := range names {
				dst := filepath.Join(assets, name) + ".previous"
				var err error
				if previous[name] {
					err = replaceGeoFile(filepath.Join(backupDir, name+".previous"), dst)
				} else {
					err = os.Remove(dst)
				}
				if err != nil && !os.IsNotExist(err) {
					result = errors.Join(result, err)
				}
			}
		}
		return result
	}
	if !resuming {
		for _, name := range names {
			dst := filepath.Join(assets, name) + ".previous"
			var err error
			if existed[name] {
				err = replaceGeoFile(filepath.Join(backupDir, name), dst)
			} else {
				err = os.Remove(dst)
			}
			if err != nil && !os.IsNotExist(err) {
				return nil, errors.Join(err, rollback())
			}
		}
	}
	if keep {
		return rollback, nil
	}
	if resuming {
		// Complete the missing release files and provenance in place, never touching
		// the saved previous pair.
		for _, name := range names {
			dst := filepath.Join(assets, name)
			if filesEqual(filepath.Join(staged, name), dst) {
				continue
			}
			changed = append(changed, name)
			if err := replaceGeoFile(filepath.Join(staged, name), dst); err != nil {
				return nil, errors.Join(fmt.Errorf("install %s: %w", name, err), rollback())
			}
		}
		return rollback, nil
	}
	for _, name := range names {
		// Include failed replacements: Windows may have removed the destination before
		// the final rename failed.
		changed = append(changed, name)
		if err := replaceGeoFile(filepath.Join(staged, name), filepath.Join(assets, name)); err != nil {
			return nil, errors.Join(fmt.Errorf("install %s: %w", name, err), rollback())
		}
	}
	return rollback, nil
}

func replaceGeoFile(src, dst string) error {
	tmp := dst + ".new"
	want, err := copyFileHashed(src, tmp, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	got, err := fileSHA256(tmp)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("installed geo data doesn't match the verified release")
	}
	preserveOwner(tmp, dst)
	if err := syncFile(tmp); err != nil {
		return err
	}
	if err := renameGeoFile(tmp, dst); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dst))
}
