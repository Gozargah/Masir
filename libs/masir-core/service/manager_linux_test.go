//go:build linux

package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// machine points detection at an empty root and returns a function that adds files to it.
func machine(t *testing.T) (add func(path string)) {
	t.Helper()
	oldSystemd, oldOpenRC, oldLevels, oldSbin := systemdRunDir, openrcRunDir, runlevelsDir, sbinDirs
	t.Cleanup(func() {
		systemdRunDir, openrcRunDir, runlevelsDir, sbinDirs = oldSystemd, oldOpenRC, oldLevels, oldSbin
	})
	root := t.TempDir()
	systemdRunDir = filepath.Join(root, "systemd")
	openrcRunDir = filepath.Join(root, "openrc")
	runlevelsDir = filepath.Join(root, "runlevels")
	sbinDirs = []string{filepath.Join(root, "sbin")}
	t.Setenv("PATH", "")
	return func(path string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCurrentIsWhatRuns(t *testing.T) {
	for name, c := range map[string]struct {
		files []string
		want  Manager
	}{
		"a container":                        {nil, nil},
		"an image with the OpenRC package":   {[]string{"sbin/openrc-run"}, nil},
		"OpenRC booted":                      {[]string{"sbin/openrc-run", "openrc/softlevel"}, OpenRC{}},
		"systemd booted":                     {[]string{"systemd/x"}, Systemd{}},
		"systemd booted, OpenRC's tools too": {[]string{"systemd/x", "sbin/openrc-run"}, Systemd{}},
	} {
		t.Run(name, func(t *testing.T) {
			add := machine(t)
			for _, f := range c.files {
				add(f)
			}
			if got := Current(); got != c.want {
				t.Fatalf("Current = %#v, want %#v", got, c.want)
			}
			if Supported() != (c.want != nil) {
				t.Fatalf("Supported = %v", Supported())
			}
			if c.want == nil && (Installed() || Supervised() || Status() != (Info{}) || Output() != "") {
				t.Fatal("something is claimed about a service that can't exist")
			}
		})
	}
}

func TestOpenRCSupervisedNeedsTheVariableAndTheSupervisor(t *testing.T) {
	old := parentName
	t.Cleanup(func() { parentName = old })
	for _, c := range []struct {
		env, parent string
		want        bool
	}{
		{"openrc", "supervise-daemo", true},
		{"openrc", "init", false}, // its supervisor was killed
		{"", "supervise-daemo", false},
	} {
		t.Setenv(SupervisorEnv, c.env)
		parentName = func() string { return c.parent }
		if got := (OpenRC{}).Supervised(); got != c.want {
			t.Errorf("env %q, parent %q: %v", c.env, c.parent, got)
		}
	}
}

func TestOpenRCDisableNamesTheRunlevelsThatHaveIt(t *testing.T) {
	add := machine(t)
	if (OpenRC{}).Enabled() || (OpenRC{}).Disable() != nil {
		t.Fatal("enabled with no runlevel")
	}
	add("runlevels/default/masird")
	add("runlevels/custom/masird")
	add("runlevels/boot/other")
	add("sbin/rc-update")
	argv := (OpenRC{}).Disable()
	if want := []string{filepath.Join(sbinDirs[0], "rc-update"), "--quiet", "del", "masird", "custom", "default"}; !slices.Equal(argv, want) {
		t.Fatalf("Disable = %v, want %v", argv, want)
	}
	if !(OpenRC{}).Enabled() {
		t.Fatal("not enabled")
	}
}
