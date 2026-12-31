package main

import "golang.org/x/sys/unix"

func remoteDesktop() bool { return false }

// processAt leaves out the connection: without it only a person at a terminal can keep a
// tunnel, or --yes.
func processAt(pid int) (process, bool) {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return process{}, false
	}
	return process{name: unix.ByteSliceToString(p.Proc.P_comm[:]), parent: int(p.Eproc.Ppid)}, true
}
