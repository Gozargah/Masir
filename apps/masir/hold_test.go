package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// recordHold replaces the hold with one that writes down when it starts and ends.
func recordHold(t *testing.T) *[]string {
	t.Helper()
	old := holdTrafficFn
	t.Cleanup(func() { holdTrafficFn = old })
	did := new([]string)
	holdTrafficFn = func(user string) func() {
		*did = append(*did, "hold "+user)
		return func() { *did = append(*did, "release") }
	}
	return did
}

func TestAServiceRestartForAnImportHoldsTraffic(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		stop, resume error
		want         []string
	}{
		"works":         {nil, nil, []string{"hold 501", "stop", "resume"}},
		"doesn't stop":  {broken, nil, []string{"hold 501", "stop", "release"}},
		"doesn't start": {nil, broken, []string{"hold 501", "stop", "resume", "release"}},
	} {
		t.Run(name, func(t *testing.T) {
			did := recordHold(t)
			step := func(name string, err error) func() error {
				return func() error { *did = append(*did, name); return err }
			}
			stop, resume := heldRestart("501", step("stop", tc.stop), step("resume", tc.resume))
			if err := stop(); !errors.Is(err, tc.stop) {
				t.Fatal(err)
			} else if err == nil {
				if err := resume(); !errors.Is(err, tc.resume) {
					t.Fatal(err)
				}
			}
			if !slices.Equal(*did, tc.want) {
				t.Fatalf("%q, want %q", *did, tc.want)
			}
		})
	}
}

func TestOnlyADefinitionThatRestartsTheServiceHoldsTraffic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit")
	if err := os.WriteFile(path, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := applyServiceDefinitionFn
	t.Cleanup(func() { applyServiceDefinitionFn = old })
	for name, tc := range map[string]struct {
		text  string
		retry bool
		fails error
		want  []string
	}{
		"unchanged": {"same", false, nil, nil},
		"retried":   {"same", true, nil, []string{"hold 501", "apply"}},
		"changed":   {"new", false, nil, []string{"hold 501", "apply"}},
		"fails":     {"new", false, errors.New("no"), []string{"hold 501", "apply", "release"}},
	} {
		t.Run(name, func(t *testing.T) {
			did := recordHold(t)
			applyServiceDefinitionFn = func(string, string, bool) error { *did = append(*did, "apply"); return tc.fails }
			if err := applyHeld(path, tc.text, "501", tc.retry); !errors.Is(err, tc.fails) {
				t.Fatal(err)
			}
			if !slices.Equal(*did, tc.want) {
				t.Fatalf("%q, want %q", *did, tc.want)
			}
		})
	}
}
