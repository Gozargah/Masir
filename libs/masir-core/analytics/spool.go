// Package analytics holds the small parts of analytics shared by the CLI and the
// daemon: the local event spool used when the daemon can't accept an event.
package analytics

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/fileops"
)

const (
	maxSpoolEvents = 100
	maxSpoolBytes  = 256 << 10
)

// Event is one spooled client event.
type Event struct {
	ID         string         `json:"id,omitempty"`
	Event      string         `json:"event"`
	Properties map[string]any `json:"properties"`
	CreatedAt  time.Time      `json:"created_at"`
}

// SpoolDir is where the CLI leaves events the daemon couldn't take.
func SpoolDir(configDir string) string { return filepath.Join(configDir, "analytics", "spool") }

// WriteSpool stores one event for the daemon to drain later. It is safe to call from
// several CLI processes: each event is a separate atomically-written file.
func WriteSpool(configDir string, e Event) error {
	if e.ID == "" {
		e.ID = EventID()
	}
	props := make(map[string]any, len(e.Properties)+1)
	maps.Copy(props, e.Properties)
	props["event_id"] = e.ID
	e.Properties = props
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	dir := SpoolDir(configDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%d-%s.json", e.CreatedAt.UnixNano(), os.Getpid(), randSuffix())
	if err := writeAtomic(filepath.Join(dir, name), raw); err != nil {
		return err
	}
	pruneSpool(dir)
	return nil
}

func pruneSpool(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		name string
		size int64
	}
	files := make([]item, 0, len(entries))
	var total int64
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		files = append(files, item{ent.Name(), info.Size()})
		total += info.Size()
	}
	// os.ReadDir already returns entries sorted lexicographically by name.
	for len(files) > maxSpoolEvents || total > maxSpoolBytes {
		if len(files) == 0 {
			break
		}
		_ = os.Remove(filepath.Join(dir, files[0].name))
		total -= files[0].size
		files = files[1:]
	}
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := fileops.Rename(tmpName, path); err != nil {
		return err
	}
	keep = true
	return nil
}

func randSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
