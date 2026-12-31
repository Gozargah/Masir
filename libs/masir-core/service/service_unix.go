//go:build !windows

package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefinitionPath is the launchd plist or systemd unit; empty where there's no service yet.
func DefinitionPath() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/LaunchDaemons/" + Label + ".plist"
	case "linux":
		return "/etc/systemd/system/masird.service"
	default:
		return ""
	}
}

// InstallDir holds the service's own copy of masir: a root daemon must not run a binary
// the user can modify.
func InstallDir() string {
	if runtime.GOOS == "darwin" {
		return "/Library/PrivilegedHelperTools/masir"
	}
	return "/usr/local/lib/masir"
}

// BinaryPath is the masir executable the service runs, and the file an update replaces.
// On macOS it is capitalized: Login Items falls back to the executable's name for a
// legacy daemon, so "Masir" is the name the person sees.
func BinaryPath() string {
	name := "masir"
	if runtime.GOOS == "darwin" {
		name = "Masir"
	}
	return filepath.Join(InstallDir(), name)
}

// Supported reports whether masir can install its daemon as a service on this OS.
func Supported() bool { return DefinitionPath() != "" }

func Installed() bool {
	p := DefinitionPath()
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

const statusQueryTimeout = 2 * time.Second

func queryStatus() Info {
	switch runtime.GOOS {
	case "darwin":
		return darwinStatus()
	case "linux":
		return linuxStatus()
	}
	return Info{}
}

// darwinStatus asks launchd about the job: print succeeds while it is loaded, and the
// state line says whether it is running. A user can also disable it in Login Items, which
// print-disabled shows.
func darwinStatus() Info {
	p := DefinitionPath()
	if p == "" {
		return Info{}
	}
	if _, err := os.Stat(p); err != nil {
		return Info{}
	}
	info := Info{Installed: true, Enabled: true}
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "launchctl", "print", "system/"+Label).Output()
	info.Running = err == nil && strings.Contains(string(out), "state = running")
	if disabled, err := exec.CommandContext(ctx, "launchctl", "print-disabled", "system").Output(); err == nil {
		if strings.Contains(string(disabled), `"`+Label+`" => disabled`) {
			info.Enabled = false
		}
	}
	return info
}

// Ended reports whether the installed service is stopped for good: it won't start its
// daemon again by itself, as it does within a moment after a crash. When systemd doesn't
// say, the answer is no.
func Ended(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, statusQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "--value", "masird.service").Output()
	return err == nil && endedState(strings.TrimSpace(string(out)))
}

// endedState reads systemd's ActiveState. A service between a crash and its restart is
// "activating"; "failed" is one that systemd gave up on.
func endedState(state string) bool { return state == "inactive" || state == "failed" }

// linuxStatus asks systemd in a single call for ActiveState and UnitFileState.
func linuxStatus() Info {
	p := DefinitionPath()
	if p == "" {
		return Info{}
	}
	if _, err := os.Stat(p); err != nil {
		return Info{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "-p", "UnitFileState", "--value", "masird.service").Output()
	if err != nil {
		return Info{Installed: true}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var activeState, unitState string
	if len(lines) >= 1 {
		activeState = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 {
		unitState = strings.TrimSpace(lines[1])
	}
	running := activeState == "active" || activeState == "reloading"
	enabled := false
	switch unitState {
	case "enabled", "enabled-runtime", "static", "indirect", "generated", "alias":
		enabled = true
	}
	return Info{
		Installed: true,
		Running:   running,
		Enabled:   enabled,
	}
}
