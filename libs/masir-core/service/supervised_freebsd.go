package service

import (
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Supervised reports whether the service's daemon(8) started this process: it is the
// parent, and the one the pid file names. A daemon that sudo or a shell started has
// another parent, and one whose supervisor was killed belongs to init.
func Supervised() bool { return supervisor() > 0 }

// supervisor is the pid of the daemon(8) that would start this process again, or 0.
func supervisor() int {
	parent := os.Getppid()
	raw, err := os.ReadFile(RCPidFile)
	if err != nil || parent <= 1 || rcPid(raw) != parent {
		return 0
	}
	// The file may have outlived its daemon(8), and the pid may be another program's now.
	path, err := unix.SysctlRaw("kern.proc.pathname", parent)
	if err != nil || strings.TrimRight(string(path), "\x00") != RCSupervisor {
		return 0
	}
	return parent
}

// EndSupervision tells the service's daemon(8) not to start this process again. daemon(8)
// restarts whatever it runs however it ended, where systemd and launchd leave a daemon that
// exited cleanly stopped, and `masir daemon stop` has to stay stopped here too.
func EndSupervision() error {
	pid := supervisor()
	if pid == 0 {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}
