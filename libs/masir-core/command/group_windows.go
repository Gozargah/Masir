package command

import "os/exec"

// Windows has no signal to ask with, and what masir runs there with a limit starts nothing
// of its own.
func group(*exec.Cmd) {}

func terminate(cmd *exec.Cmd) { _ = cmd.Process.Kill() }

func kill(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
