package doctor

import (
	"os/exec"
	"syscall"
)

// quiet keeps a console window from flashing up when the app, which has no
// console of its own, runs a command-line tool.
func quiet(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}
