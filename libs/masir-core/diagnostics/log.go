// Package diagnostics writes local operation failures independently of telemetry.
package diagnostics

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

var (
	quoted     = regexp.MustCompile(`"(?:\\[^\n]|[^"\\\n])*"|` + "`[^`]*`")
	credential = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://(?:\\.|[^\s"<>])+|\b(?:bearer\s+|basic\s+|(?:token|password|secret|api[_-]?key|authorization|cookie)\s*[:=]\s*(?:(?:bearer|basic)\s+)?)(?:\\.|[^\s,;])+`)
)

// Redact each line independently so quoted text cannot swallow a joined cause.
func Redact(detail string) string {
	lines := strings.Split(detail, "\n")
	for i, line := range lines {
		// Consume complete quoted strings first, including escaped quotes, so a
		// credential cannot end early and leave its tail outside the match.
		line = quoted.ReplaceAllString(line, "<str>")
		lines[i] = analytics.RedactMessage(credential.ReplaceAllString(line, "<redacted>"))
	}
	return strings.Join(lines, "\n")
}

// Each process owns a separate file. Serialize rotation and append in this process
// with fileMu, and across processes with an advisory lock on a sibling file.
var fileMu sync.Mutex

const (
	maxRecordBytes       = 1 << 20
	maxLogBytes    int64 = 1 << 20
	truncatedMark        = "\n…[truncated]"
)

func truncatedPrefix(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	if limit <= 0 {
		return "", true
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// marshalRecord keeps every successful append within what Recent can read back.
func marshalRecord(e Entry) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil || len(b) <= maxRecordBytes {
		return b, err
	}
	limit := min(len(e.Detail), maxRecordBytes)
	for {
		prefix, cut := truncatedPrefix(e.Detail, limit)
		candidate := e
		candidate.Detail = prefix
		if cut {
			candidate.Detail += truncatedMark
		}
		b, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(b) <= maxRecordBytes {
			return b, nil
		}
		if limit == 0 {
			return nil, errors.New("diagnostic record exceeds size limit")
		}
		over := len(b) - maxRecordBytes
		next := limit - max(over, max(1, limit/4))
		if next < 0 {
			next = 0
		}
		if next >= limit {
			next = limit - 1
		}
		limit = next
	}
}

func requireRegularFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("diagnostic log must be a regular file")
	}
	return nil
}

func Append(path string, e Entry) error {
	e.Detail = Redact(e.Detail)
	e.Source = Redact(e.Source)
	b, err := marshalRecord(e)
	if err != nil {
		return err
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	lock, err := openDiagnosticLock(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockFile(lock); err != nil {
		return err
	}
	defer unlockFile(lock)
	return appendLocked(path, b)
}

// appendLocked repairs a torn final line and appends one complete record while the
// caller holds the cross-process lock. Without the repair, the next record would be
// glued to an interrupted crash/disk-full line and swallowed by Recent.
func appendLocked(path string, record []byte) (err error) {
	f, err := openDiagnosticAppend(path)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("diagnostic log must be a regular file")
	}
	if info.Size()+int64(len(record))+1 > maxLogBytes && info.Size() > 0 {
		if e := f.Close(); e != nil {
			f = nil
			return e
		}
		f = nil
		if li, e := os.Lstat(path); e != nil {
			return e
		} else if !li.Mode().IsRegular() {
			return errors.New("diagnostic log must be a regular file")
		}
		if e := os.Rename(path, path+".1"); e != nil {
			return e
		}
		f, err = openDiagnosticAppend(path)
		if err != nil {
			return err
		}
		if info, err = f.Stat(); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("diagnostic log must be a regular file")
		}
	}
	if err := repairTail(f, info.Size()); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	line := make([]byte, 0, len(record)+1)
	line = append(line, record...)
	line = append(line, '\n')
	n, werr := f.Write(line)
	if werr == nil && n != len(line) {
		werr = io.ErrShortWrite
	}
	return werr
}

// repairTail truncates an incomplete final line (no trailing newline) so the next
// record starts on a fresh line. A complete file is left untouched.
func repairTail(f *os.File, size int64) error {
	if size <= 0 {
		return nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	cut := int64(0)
	buf := make([]byte, 32<<10)
	for end := size; end > 0; {
		start := end - int64(len(buf))
		if start < 0 {
			start = 0
		}
		n := int(end - start)
		read, err := f.ReadAt(buf[:n], start)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if read == 0 {
			break
		}
		if i := bytes.LastIndexByte(buf[:read], '\n'); i >= 0 {
			cut = start + int64(i) + 1
			break
		}
		end = start
	}
	if err := f.Truncate(cut); err != nil {
		return err
	}
	_, err := f.Seek(0, io.SeekEnd)
	return err
}

// Recent reads only our structured records. Ignore legacy text and incomplete
// final lines (the other process may still be appending a record).
func Recent(path string, limit int) ([]Entry, error) {
	var entries []Entry
	for _, name := range []string{path + ".1", path} {
		f, err := openDiagnosticRead(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if !info.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("diagnostic log must be a regular file")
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
