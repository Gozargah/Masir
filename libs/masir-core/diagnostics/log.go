// Package diagnostics writes local operation failures independently of telemetry.
package diagnostics

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/analytics"
)

// Detail includes supplemental startup output when a failure carries it.
func Detail(err error) string {
	var extra interface{ Detail() string }
	if errors.As(err, &extra) && extra.Detail() != "" {
		return err.Error() + "\n" + extra.Detail()
	}
	return err.Error()
}

type Entry struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	Component string    `json:"component"`
	Action    string    `json:"action"`
	Detail    string    `json:"detail"`
	ID        string    `json:"operation_id,omitempty"`
	Source    string    `json:"source,omitempty"`
	Duration  int64     `json:"duration_ms,omitempty"`
	Version   string    `json:"version,omitempty"`
}

var credential = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"<>]+|\b(?:bearer\s+|basic\s+|(?:token|password|secret|api[_-]?key|authorization|cookie)\s*[:=]\s*(?:(?:bearer|basic)\s+)?)[^\s,;]+`)

// Redact each line independently so quoted text cannot swallow a joined cause.
func Redact(detail string) string {
	lines := strings.Split(detail, "\n")
	for i, line := range lines {
		lines[i] = analytics.RedactMessage(credential.ReplaceAllString(line, "<redacted>"))
	}
	return strings.Join(lines, "\n")
}

// Each process owns a separate file. Serialize rotation with append.
var fileMu sync.Mutex

func Append(path string, e Entry) error {
	e.Detail = Redact(e.Detail)
	e.Source = Redact(e.Source)
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("diagnostic log must be a regular file")
		}
		if info.Size()+int64(len(b))+1 > 1<<20 && info.Size() > 0 {
			if err := os.Rename(path, path+".1"); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// Recent reads only our structured records. Ignore legacy text and incomplete
// final lines (the other process may still be appending a record).
func Recent(path string, limit int) ([]Entry, error) {
	var entries []Entry
	for _, name := range []string{path + ".1", path} {
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("diagnostic log must be a regular file")
		}
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		if info.Size() > 2<<20 {
			_, err = f.Seek(info.Size()-(2<<20), 0)
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 2<<20)
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) == nil && !e.Time.IsZero() && e.Detail != "" {
				entries = append(entries, e)
			}
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}
