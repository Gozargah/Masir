//go:build !windows && !linux

package main

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// processOwner is a process's name and the accounts it runs for: its real uid and its
// effective one. ps is by its own path: root mustn't take a program from the person's PATH.
func processOwner(pid int) (name, real, effective string, ok bool) {
	if pid <= 0 { // above a jail's first process; FreeBSD's ps calls its kernel that
		return "", "", "", false
	}
	out, err := exec.Command("/bin/ps", "-o", "ruid=", "-o", "uid=", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) < 3 {
		return "", "", "", false
	}
	return filepath.Base(strings.Join(f[2:], " ")), f[0], f[1], true
}
