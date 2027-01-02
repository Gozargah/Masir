//go:build !windows

package command

import (
	"os/exec"
	"syscall"
)

// group gives the command a process group of its own, so that what it starts can be ended
// with it. What a command leaves running on purpose, as daemon(8) does, starts a session of
// its own and isn't in it.
func group(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if !cmd.SysProcAttr.Setsid { // a session is a group already
		cmd.SysProcAttr.Setpgid = true
	}
}

// terminate asks the command's group to leave: a service script then undoes what it had
// begun, which a kill would leave behind.
func terminate(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }

func kill(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
