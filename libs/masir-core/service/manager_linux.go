//go:build linux

package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// Manager is the init system that runs masir's service on this Linux machine. Whatever
// installs, starts, stops or asks about the service goes through it, so that supporting
// another init system is one more implementation. A command is an argv to run as root; nil
// means this manager needs none for that step.
type Manager interface {
	// Name is what a person calls it.
	Name() string
	// DefinitionPath is the file that defines the service, and DefinitionMode its mode.
	DefinitionPath() string
	DefinitionMode() os.FileMode
	// Output says where the service's output goes, for a person who has to read it.
	Output() string

	Status() Info
	Active() bool
	Enabled() bool
	// Ended reports whether the service is stopped for good: it won't start its daemon again
	// by itself, as it does within a moment after a crash. When that isn't clear, it is no.
	Ended(ctx context.Context) bool
	// Supervised reports whether the manager started this process as masir's service.
	Supervised() bool

	Reload() []string // makes the manager read a definition that changed
	Enable() []string
	Disable() []string
	Start() []string
	Stop() []string
	Restart() []string    // starts it too when it's stopped
	TryRestart() []string // leaves a stopped service stopped
	// StopSelf asks the manager to stop the service this process is, if it would start it
	// again after a clean exit. It reports whether it asked: the stop then arrives as a
	// signal, and exiting before that would race the restart.
	StopSelf() bool
}

// Current is the init system that runs this machine, or nil when there is none that masir
// knows, as in most containers. Installed isn't enough: a distribution can ship one init
// system's commands and boot another, and a container image can hold them with nothing
// running at all.
func Current() Manager {
	for _, m := range []struct {
		running func() bool
		Manager
	}{{systemdRunning, Systemd{}}, {openrcRunning, OpenRC{}}} {
		if m.running() {
			return m.Manager
		}
	}
	return nil
}

// Where the init systems keep their state. Tests point them elsewhere.
var (
	systemdRunDir = "/run/systemd/system"
	openrcRunDir  = "/run/openrc"
	runlevelsDir  = "/etc/runlevels"
	sbinDirs      = []string{"/sbin", "/usr/sbin", "/usr/bin"}
)

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sbin is a system command, also for a person whose PATH leaves out the directories that
// hold it.
func sbin(name string) string {
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	for _, dir := range sbinDirs {
		if p := filepath.Join(dir, name); exists(p) {
			return p
		}
	}
	return name
}

// SystemCommand is where the system command name is, such as ip, which some distributions keep
// out of an ordinary account's PATH.
func SystemCommand(name string) string { return sbin(name) }

func linuxDefinitionPath() string {
	if m := Current(); m != nil {
		return m.DefinitionPath()
	}
	return ""
}

func linuxStatus() Info {
	m := Current()
	if m == nil || !exists(m.DefinitionPath()) {
		return Info{}
	}
	return m.Status()
}

// Supervised reports whether the service manager started this process, which is what tells
// a service restart from a stray session daemon that a CLI spawned with sudo.
func Supervised() bool {
	m := Current()
	return m != nil && m.Supervised()
}

// StopSelf has the service manager stop the service this process is, when a clean exit
// isn't enough for that. It reports whether a stop signal will come.
func StopSelf() bool {
	m := Current()
	return m != nil && m.Supervised() && m.StopSelf()
}

// Ended reports whether the installed service is stopped for good; see Manager.
func Ended(ctx context.Context) bool {
	m := Current()
	return m != nil && m.Ended(ctx)
}

// Output says where the installed service's output goes.
func Output() string {
	if m := Current(); m != nil {
		return m.Output()
	}
	return ""
}

func succeeds(argv ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Run() == nil
}
