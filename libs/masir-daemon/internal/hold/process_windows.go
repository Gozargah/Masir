package hold

import (
	"context"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// detached lets the hold outlive the service, without a console window.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}

// terminate ends the process. Windows removes its adapter, routes and filters with it.
func terminate(p *os.Process) { _ = p.Kill() }

// There is no lock: the adapter's name does that job, and the daemon leaves no DNS
// settings behind that its successor would have to know about.
func lock(context.Context) (func(), error) { return func() {}, nil }

// Active is false on Windows, where the hold itself keeps lookups in (see config).
func Active() bool { return false }

// Wait returns at once, as Active is never true.
func Wait(context.Context) {}

// Claim does nothing: on Windows Xray sets the DNS on its adapter, and it ends with it.
func Claim(context.Context) (release func()) { return func() {} }

func tryClaim() (release func(), ok bool) { return func() {}, true }
