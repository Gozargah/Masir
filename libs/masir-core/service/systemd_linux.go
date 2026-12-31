//go:build linux

package service

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

const systemdUnit = "masird.service"

// Systemd is the Manager of most distributions.
type Systemd struct{}

// systemdRunning is sd_booted(3): the directory exists only while systemd is the init.
func systemdRunning() bool { return isDir(systemdRunDir) }

func (Systemd) Name() string                { return "systemd" }
func (Systemd) DefinitionPath() string      { return "/etc/systemd/system/" + systemdUnit }
func (Systemd) DefinitionMode() os.FileMode { return 0o644 }
func (Systemd) Output() string {
	return "the system journal (`journalctl -u " + systemdUnit + "`)"
}

// Status asks for ActiveState and UnitFileState in a single call.
func (Systemd) Status() Info {
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "-p", "UnitFileState", "--value", systemdUnit).Output()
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
	info := Info{Installed: true, Running: activeState == "active" || activeState == "reloading"}
	switch unitState {
	case "enabled", "enabled-runtime", "static", "indirect", "generated", "alias":
		info.Enabled = true
	}
	return info
}

func (Systemd) Active() bool  { return succeeds("systemctl", "is-active", "--quiet", systemdUnit) }
func (Systemd) Enabled() bool { return succeeds("systemctl", "is-enabled", "--quiet", systemdUnit) }

// Ended: between a crash and its restart the unit is "activating".
func (Systemd) Ended(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, statusQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "--value", systemdUnit).Output()
	return err == nil && endedState(strings.TrimSpace(string(out)))
}

// endedState reads systemd's ActiveState; "failed" is a unit that systemd gave up on.
func endedState(state string) bool { return state == "inactive" || state == "failed" }

// Supervised: systemd puts an invocation id in the environment of every unit it starts.
func (Systemd) Supervised() bool { return os.Getenv("INVOCATION_ID") != "" }

func (Systemd) Reload() []string     { return []string{"systemctl", "daemon-reload"} }
func (Systemd) Enable() []string     { return []string{"systemctl", "enable", systemdUnit} }
func (Systemd) Disable() []string    { return []string{"systemctl", "disable", systemdUnit} }
func (Systemd) Start() []string      { return []string{"systemctl", "start", systemdUnit} }
func (Systemd) Stop() []string       { return []string{"systemctl", "stop", systemdUnit} }
func (Systemd) Restart() []string    { return []string{"systemctl", "restart", systemdUnit} }
func (Systemd) TryRestart() []string { return []string{"systemctl", "try-restart", systemdUnit} }

// StopSelf: Restart=on-failure leaves the unit stopped after a clean exit.
func (Systemd) StopSelf() bool { return false }
