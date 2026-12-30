//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeRC is a machine with rc(8): it records the calls and keeps the state they leave.
type fakeRC struct {
	calls            []string
	enabled, running bool
	failRestart      int // how many restarts fail
	failForget       bool
	failStop         bool // it can't be stopped
	leaving          bool // it goes away by itself before rc(8) stops it
}

func (f *fakeRC) service(path string) rcService {
	return rcService{
		path:    path,
		running: func() bool { return f.running },
		ok:      func(string, ...string) bool { return f.enabled },
		run: func(name string, args ...string) error {
			call := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, call)
			switch call {
			case "sysrc -q masird_enable=YES":
				f.enabled = true
			case "sysrc -iqx masird_enable":
				if f.failForget {
					return errors.New("rc.conf is read-only")
				}
				f.enabled = false
			case "service masird onestop":
				f.running = f.failStop && f.running
				if f.failStop || f.leaving {
					return errors.New("masird not running?")
				}
			case "service masird onestart", "service masird onerestart":
				if was := f.running; was != (args[1] == "onerestart") {
					return errors.New("wrong verb for a service that runs or doesn't: " + call)
				}
				f.running = false
				if f.failRestart > 0 {
					f.failRestart--
					return errors.New("restart failed")
				}
				f.running = true
			default:
				return errors.New("unexpected call: " + call)
			}
			return nil
		},
	}
}

func rcPath(t *testing.T, old string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "etc", "rc.d", "masird") // rc.d is missing on a system without packages
	if old != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(old), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestRCScriptIsAShellScriptThatNamesItsUser(t *testing.T) {
	path := rcPath(t, rcScript("/usr/local/lib/masir/masir", 1001))
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	if got := definedUser(path); got != "1001" {
		t.Errorf("the script serves %q, want 1001: masir finds the service's socket by it", got)
	}
	text := fileText(t, path)
	for _, want := range []string{
		`rcvar="masird_enable"`, "# KEYWORD: shutdown", "-P ${pidfile}", " -r ",
		"exec /usr/local/lib/masir/masir daemon run", `pidfile="/var/run/masird.pid"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if strings.Contains(text, "%!") {
		t.Error("the script has an unfilled verb")
	}
}

func TestRCInstall(t *testing.T) {
	f := &fakeRC{}
	path := rcPath(t, "")
	if err := f.service(path).install("new"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"sysrc -q masird_enable=YES", "service masird onestart"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("script mode = %v, %v; rc(8) only runs an executable one", fi.Mode(), err)
	}
}

func TestRCInstallFailureRestoresWhatWasThere(t *testing.T) {
	for _, tc := range []struct {
		name             string
		old              string
		enabled, running bool
	}{
		{name: "nothing"},
		{name: "running", old: "old", enabled: true, running: true},
		{name: "stopped and off at boot", old: "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRC{enabled: tc.enabled, running: tc.running, failRestart: 1}
			path := rcPath(t, tc.old)
			err := f.service(path).install("new")
			if err == nil || !strings.Contains(err.Error(), "restart failed") {
				t.Fatalf("err = %v, want the restart's failure", err)
			}
			if got := fileText(t, path); got != tc.old {
				t.Errorf("script = %q, want %q", got, tc.old)
			}
			if f.enabled != tc.enabled || f.running != tc.running {
				t.Errorf("enabled, running = %v, %v; want %v, %v", f.enabled, f.running, tc.enabled, tc.running)
			}
		})
	}
}

func TestRCInstallReportsAFailedRollback(t *testing.T) {
	f := &fakeRC{failRestart: 1, failForget: true}
	err := f.service(rcPath(t, "")).install("new")
	if err == nil || !strings.Contains(err.Error(), "restart failed") || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("err = %v, want both failures", err)
	}
}

func TestRCApply(t *testing.T) {
	for _, tc := range []struct {
		name          string
		old, text     string
		running       bool
		retry         bool
		restarts      int
		failRestart   int
		wantScript    string
		wantErr       bool
		wantStillRuns bool
	}{
		{name: "same", old: "a", text: "a", running: true, wantScript: "a", wantStillRuns: true},
		{name: "same, retried", old: "a", text: "a", running: true, retry: true, restarts: 1, wantScript: "a", wantStillRuns: true},
		{name: "changed", old: "a", text: "b", running: true, restarts: 1, wantScript: "b", wantStillRuns: true},
		{name: "changed while stopped", old: "a", text: "b", wantScript: "b"},
		{name: "new one doesn't start", old: "a", text: "b", running: true, failRestart: 1, restarts: 2, wantScript: "a", wantErr: true, wantStillRuns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRC{enabled: true, running: tc.running, failRestart: tc.failRestart}
			path := rcPath(t, tc.old)
			err := f.service(path).apply(tc.text, tc.retry)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			// Then an update keeps holding traffic: the old service's tunnel is on its way.
			if err != nil && !errors.As(err, new(serviceBackError)) {
				t.Errorf("%v doesn't say that the service runs again", err)
			}
			if got := fileText(t, path); got != tc.wantScript {
				t.Errorf("script = %q, want %q", got, tc.wantScript)
			}
			if len(f.calls) != tc.restarts || f.running != tc.wantStillRuns || !f.enabled {
				t.Errorf("calls = %q, running %v, enabled %v", f.calls, f.running, f.enabled)
			}
		})
	}
}

func TestRCUninstall(t *testing.T) {
	f := &fakeRC{enabled: true, running: true}
	path := rcPath(t, "old")
	if err := f.service(path).uninstall(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"service masird onestop", "sysrc -iqx masird_enable"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	if fileText(t, path) != "" || f.enabled || f.running {
		t.Error("the service is still there")
	}
}

// The daemon is asked over its socket first, so its supervisor can be gone by the time
// rc(8) looks for it. That is no failure; a service that still runs is.
func TestRCUninstallOfAServiceThatIsLeaving(t *testing.T) {
	f := &fakeRC{enabled: true, running: true, leaving: true}
	path := rcPath(t, "old")
	if err := f.service(path).uninstall(); err != nil {
		t.Fatal(err)
	}
	if fileText(t, path) != "" || f.enabled {
		t.Error("the service is still there")
	}

	f = &fakeRC{enabled: true, running: true, failStop: true}
	path = rcPath(t, "old")
	if err := f.service(path).uninstall(); err == nil || fileText(t, path) != "old" || !f.enabled {
		t.Errorf("err = %v; a service that still runs must stay installed", err)
	}
}
