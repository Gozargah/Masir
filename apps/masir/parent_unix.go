//go:build !windows && !linux

package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/command"
)

// psPath is a variable so tests can stand in for ps.
var psPath = "/bin/ps"

// ps asks about processes. One that gives no answer is remembered, so that what follows
// doesn't wait for it again, and none of it is taken for an answer.
func ps(args ...string) ([]byte, error) {
	if psSilent.Load() {
		return nil, command.ErrNoAnswer
	}
	out, err := command.Output(appCtx, psLimit, exec.Command(psPath, args...))
	if errors.Is(err, command.ErrNoAnswer) || errors.Is(err, context.Canceled) {
		psSilent.Store(true)
	}
	return out, err
}

// processOwner is a process's name and the accounts it runs for: its real uid and its
// effective one. ps is by its own path: root mustn't take a program from the person's PATH.
func processOwner(pid int) (name, real, effective string, ok bool) {
	if pid <= 0 { // above a jail's first process; FreeBSD's ps calls its kernel that
		return "", "", "", false
	}
	out, err := ps("-o", "ruid=", "-o", "uid=", "-o", "comm=", "-p", strconv.Itoa(pid))
	f := strings.Fields(string(out))
	if err != nil || len(f) < 3 {
		return "", "", "", false
	}
	return filepath.Base(strings.Join(f[2:], " ")), f[0], f[1], true
}
