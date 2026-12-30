//go:build !windows

package service

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// RCName is the FreeBSD service: its rc.d script, and masird_enable in rc.conf.
const RCName = "masird"

// RCPidFile holds the pid of the daemon(8) that supervises masir on FreeBSD. Only root can
// read it: daemon(8) locks the file, and a lock anybody could take would stop the service
// from starting.
const RCPidFile = "/var/run/masird.pid"

// RCSupervisor is the program that keeps the FreeBSD service running.
const RCSupervisor = "/usr/sbin/daemon"

// rcStatus asks rc.conf whether the service starts at boot, and the process table whether
// its supervisor runs now.
func rcStatus() Info {
	if _, err := os.Stat(DefinitionPath()); err != nil {
		return Info{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()
	return Info{
		Installed: true,
		Running:   RCRunning(ctx),
		Enabled:   exec.CommandContext(ctx, "service", RCName, "enabled").Run() == nil,
	}
}

// RCRunning reports whether the FreeBSD service's supervisor runs now. Unlike Status it
// remembers nothing, for whoever has just started or stopped it.
func RCRunning(ctx context.Context) bool {
	raw, err := os.ReadFile(RCPidFile)
	if err == nil {
		pid := rcPid(raw)
		return pid > 0 && syscall.Kill(pid, 0) == nil
	}
	if os.IsNotExist(err) {
		return false
	}
	// Everybody but root reads the title that daemon(8) gives itself.
	return exec.CommandContext(ctx, "pgrep", "-q", "-f", `^daemon: `+RCName+`\[`).Run() == nil
}

// rcPid is the pid in a pid file, or 0.
func rcPid(raw []byte) int {
	pid, err := strconv.Atoi(string(bytes.TrimSpace(raw)))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}
