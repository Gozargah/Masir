//go:build linux

package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const openrcService = "masird"

// SupervisorEnv is set by masir's OpenRC script for the daemon it starts, because
// supervise-daemon gives its child nothing else to recognize it by.
const SupervisorEnv = "MASIR_SUPERVISOR"

// OpenRCSupervisor is SupervisorEnv's value there.
const OpenRCSupervisor = "openrc"

// OpenRC is the Manager of Alpine and of the distributions that offer it instead of
// systemd. The service runs under its supervise-daemon.
type OpenRC struct{}

// openrcRunning: OpenRC records the runlevel it has entered, so the file is there once it
// has booted the machine, and not in an image that only has the package.
func openrcRunning() bool {
	return exists(filepath.Join(openrcRunDir, "softlevel")) &&
		slices.ContainsFunc(sbinDirs, func(dir string) bool { return exists(filepath.Join(dir, "openrc-run")) })
}

func (OpenRC) Name() string                { return "OpenRC" }
func (OpenRC) DefinitionPath() string      { return "/etc/init.d/" + openrcService }
func (OpenRC) DefinitionMode() os.FileMode { return 0o755 }
func (OpenRC) Output() string              { return OpenRCLog }

// OpenRCLog is the service's output there: OpenRC has no journal, and a small system may
// run no logger. The daemon keeps this file private and short, as on macOS.
const OpenRCLog = "/var/log/masird.log"

func (o OpenRC) Status() Info {
	return Info{Installed: true, Running: o.Active(), Enabled: o.Enabled()}
}

// Active: status exits 0 only while the service is started, not when it's stopping or its
// supervisor is gone.
func (OpenRC) Active() bool {
	return succeeds(sbin("rc-service"), "--quiet", openrcService, "status")
}

// Ended: OpenRC keeps a service "started" while its supervisor lives, also between a crash and
// the restart, and "starting" or "stopping" while a person's command is at it. A supervisor
// that gave up, or was killed itself, starts nothing again.
func (o OpenRC) Ended(context.Context) bool {
	for _, state := range []string{"starting", "stopping"} {
		if exists(filepath.Join(openrcRunDir, state, openrcService)) {
			return false
		}
	}
	return !o.Active()
}

func (OpenRC) Enabled() bool { return len(openrcRunlevels()) > 0 }

// openrcRunlevels are the runlevels that start the service.
func openrcRunlevels() []string {
	links, _ := filepath.Glob(filepath.Join(runlevelsDir, "*", openrcService))
	var levels []string
	for _, l := range links {
		levels = append(levels, filepath.Base(filepath.Dir(l)))
	}
	return levels
}

// Supervised also looks at the parent: a daemon whose supervisor was killed keeps the
// variable, and must not take a service that was started since for its own.
func (OpenRC) Supervised() bool {
	return os.Getenv(SupervisorEnv) == OpenRCSupervisor && strings.HasPrefix(parentName(), "supervise-daem")
}

// parentName is the kernel's name for the parent process, cut to 15 bytes.
var parentName = func() string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(os.Getppid()) + "/comm")
	return strings.TrimSpace(string(b))
}

func rcService(args ...string) []string {
	return slices.Concat([]string{sbin("rc-service"), "--quiet"}, args)
}

func (OpenRC) Reload() []string { return nil } // it notices a script that changed
func (OpenRC) Enable() []string {
	return []string{sbin("rc-update"), "--quiet", "add", openrcService, "default"}
}

// Disable names the runlevels: deleting from all of them fails for each one that doesn't
// have the service.
func (OpenRC) Disable() []string {
	levels := openrcRunlevels()
	if len(levels) == 0 {
		return nil
	}
	return slices.Concat([]string{sbin("rc-update"), "--quiet", "del", openrcService}, levels)
}

func (OpenRC) Start() []string   { return rcService(openrcService, "start") }
func (OpenRC) Stop() []string    { return rcService(openrcService, "stop") }
func (OpenRC) Restart() []string { return rcService(openrcService, "restart") }
func (OpenRC) TryRestart() []string {
	return rcService("--ifstarted", openrcService, "restart")
}

// StopSelf signals the supervisor, which starts its child again whatever its exit status
// was. On SIGTERM it stops the child, marks the service stopped and exits. The daemon
// doesn't run "rc-service stop" for this: next to a restart that a person asks for in the
// same moment, the later one deletes the new supervisor's pid file and nothing can stop it.
func (OpenRC) StopSelf() bool { return syscall.Kill(os.Getppid(), syscall.SIGTERM) == nil }
