//go:build !windows

package client

import (
	"errors"
	"os"
	"syscall"
)

// detached starts the daemon in its own session, so it outlives its parent and terminal.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// terminateProcess asks the daemon and anything it started to stop. The child is a
// session leader (Setsid), so its process group id is its pid.
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	err := syscall.Kill(-p.Pid, syscall.SIGTERM)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		if err == nil {
			return nil
		}
		return p.Signal(syscall.SIGTERM)
	}
	return p.Signal(syscall.SIGTERM)
}

// killProcess is the bounded fallback when terminateProcess was ignored.
func killProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	groupErr := syscall.Kill(-p.Pid, syscall.SIGKILL)
	procErr := p.Kill()
	if procErr == nil || errors.Is(procErr, os.ErrProcessDone) || groupErr == nil {
		return nil
	}
	return procErr
}
