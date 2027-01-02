//go:build darwin

package main

import (
	"path/filepath"
	"testing"
	"time"
)

// An `open` that hangs is ended, and reported.
func TestOpeningThatNeverFinishesFails(t *testing.T) {
	limit := openLimit
	t.Cleanup(func() { openLimit = limit })
	openLimit = time.Second
	t.Setenv("PATH", filepath.Dir(stuckProgram(t, "open")))
	a := newTestApp(ukServers())
	soon(t, func() {
		if err := openFile("/tmp/masir-config.json"); err == nil {
			t.Error("openFile succeeded")
		}
		a.showLoginItems()
	})
	if len(a.notices) != 1 {
		t.Errorf("notices = %q", a.notices)
	}
}
