//go:build windows

package client

import (
	"os"
	"syscall"
)

const detachedProcess = 0x00000008 // DETACHED_PROCESS: no console tied to the parent

func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP}
}

// Windows has no SIGTERM for a detached process; terminate is a bounded kill.
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}

func killProcess(p *os.Process) error { return terminateProcess(p) }
