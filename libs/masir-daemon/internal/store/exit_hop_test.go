package store

import (
	"errors"
	"testing"
)

func TestExitHopSetting(t *testing.T) {
	dir := t.TempDir()
	st, err := Load(dir)
	if err != nil || st.Settings.ExitHop != ExitHopNone {
		t.Fatalf("a new install has %q, %v", st.Settings.ExitHop, err)
	}
	next := st.Clone()
	next.Settings.ExitHop = ExitHopWARP
	if err := SaveDiff(dir, st, next); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(dir); err != nil || got.Settings.ExitHop != ExitHopWARP {
		t.Fatalf("saved warp, read %q, %v", got.Settings.ExitHop, err)
	}
	next.Settings.ExitHop = "tor"
	if err := next.Settings.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown hop: %v", err)
	}
}
