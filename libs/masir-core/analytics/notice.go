package analytics

import (
	"bytes"
	"os"
	"path/filepath"
)

// NoticePath is the marker a client leaves once it has shown the analytics notice. The
// daemon sends nothing until it exists, so nobody is tracked before being told.
func NoticePath(configDir string) string {
	return filepath.Join(configDir, "analytics", "notice")
}

// NoticeShown reports whether a client has shown the notice for this config directory.
// An empty marker (for example a crash during creation) or a directory does not count.
func NoticeShown(configDir string) bool {
	return NoticeShownWith(os.ReadFile, configDir)
}

// NoticeShownWith is NoticeShown using a caller-supplied file reader.
func NoticeShownWith(read ReadFileFunc, configDir string) bool {
	if read == nil {
		return false
	}
	raw, err := read(NoticePath(configDir))
	return err == nil && len(bytes.TrimSpace(raw)) > 0
}

// MarkNoticeShown records that the notice is being shown.
func MarkNoticeShown(configDir string) error {
	marker := NoticePath(configDir)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		return err
	}
	return os.WriteFile(marker, []byte("shown\n"), 0o600)
}
