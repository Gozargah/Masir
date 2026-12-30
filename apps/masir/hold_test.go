package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A hold runs this executable again, which here is the test itself.
func init() { holdTrafficFn = func(string) func() { return func() {} } }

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
		stop, install, resume error
		want                  []string
	}{
		"works":              {nil, nil, nil, []string{"hold 501", "stop", "resume"}},
		"doesn't stop":       {broken, nil, nil, []string{"hold 501", "stop", "release"}},
		"doesn't resume":     {nil, broken, nil, []string{"hold 501", "stop", "release"}},
		"doesn't start":      {nil, nil, broken, []string{"hold 501", "stop", "resume", "release"}},
		"never gets to stop": {nil, nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			did := recordHold(t)
			step := func(name string, err error) func() error {
				return func() error { *did = append(*did, name); return err }
			}
			stop, resume, finish := heldRestart("501", step("stop", tc.stop), step("resume", tc.resume))
			install := func() error { // as InstallDesktopOffline, which may give up without resuming
				if tc.want == nil {
					return broken
				}
				if err := stop(); err != nil {
					return err
				}
				if tc.install != nil {
					return tc.install
				}
				return resume()
			}
			err := finish(install())
			if fails := name != "works"; fails != (err != nil) {
				t.Fatal(err)
			}
			if !slices.Equal(*did, tc.want) {
				t.Fatalf("%q, want %q", *did, tc.want)
			}
		})
	}
	t.Run("fails after the service is back", func(t *testing.T) {
		did := recordHold(t)
		ok := func() error { return nil }
		stop, resume, finish := heldRestart("501", ok, ok)
		_, _ = stop(), resume()
		if finish(broken) == nil || slices.Contains(*did, "release") {
			t.Fatalf("let go before the previous version's tunnel runs: %q", *did)
		}
	})
}

func TestOnlyADefinitionThatRestartsTheServiceHoldsTraffic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit")
	if err := os.WriteFile(path, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		text  string
		retry bool
		fails error
		want  []string
	}{
		"unchanged": {"same", false, nil, []string{"apply"}},
		"retried":   {"same", true, nil, []string{"hold 501", "apply"}},
		"changed":   {"new", false, nil, []string{"hold 501", "apply"}},
		"fails":     {"new", false, errors.New("no"), []string{"hold 501", "apply", "release"}},
		// The previous service may still be opening its tunnel.
		"undone": {"new", false, serviceBackError{errors.New("no")}, []string{"hold 501", "apply"}},
	} {
		t.Run(name, func(t *testing.T) {
			did := recordHold(t)
			apply := func() error { *did = append(*did, "apply"); return tc.fails }
			if err := applyHeld(path, tc.text, "501", tc.retry, apply); !errors.Is(err, tc.fails) {
				t.Fatal(err)
			}
			if !slices.Equal(*did, tc.want) {
				t.Fatalf("%q, want %q", *did, tc.want)
			}
		})
	}
}

func TestAFailedRollbackLetsGoOnlyWithoutAService(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		stop, restart error
		want          []string
	}{
		"doesn't stop":           {broken, nil, []string{"hold ", "release"}},
		"the service runs again": {nil, nil, []string{"hold ", "restart"}},
		"doesn't start":          {nil, broken, []string{"hold ", "restart", "release"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, bin := writeRollbackFixture(t)
			did := recordHold(t)
			oldStop, oldRestart := stopServiceForInstallFn, restartServiceFn
			t.Cleanup(func() { stopServiceForInstallFn, restartServiceFn = oldStop, oldRestart })
			stopServiceForInstallFn = func() (bool, error) { return tc.stop == nil, tc.stop }
			restartServiceFn = func() error { *did = append(*did, "restart"); return tc.restart }
			if err := rollbackHeld(bin, func(string) error { return broken }); err == nil {
				t.Fatal("no error")
			}
			if !slices.Equal(*did, tc.want) {
				t.Fatalf("%q, want %q", *did, tc.want)
			}
		})
	}
}
