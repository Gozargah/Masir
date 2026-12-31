//go:build !windows

package doctor

import "os/exec"

func quiet(cmd *exec.Cmd) *exec.Cmd { return cmd }
