//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The reader of a pipe, /dev/stdout among them, gets the document and nothing after it.
func TestExportToAPipe(t *testing.T) {
	d := &setupDaemon{}
	want := exported(t, d)
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		raw, _ := os.ReadFile(path)
		got <- string(raw)
	}()
	out, diagnostic, code := runJSONCommand(t, d, "export", "-o", path)
	if code != 0 || out != "" || diagnostic != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, diagnostic)
	}
	if doc := <-got; doc != want {
		t.Errorf("the pipe got %q", doc)
	}
}
