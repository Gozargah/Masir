//go:build linux

package service

import (
	"os"
	"strings"
)

// What container engines leave in a container, and the name of its first process.
var (
	containerMarks = []string{"/.dockerenv", "/run/.containerenv"}
	firstProcess   = "/proc/1/comm"
)

// Contained reports whether masir's files come from a container image: a container that
// runs no service manager. One that boots systemd or OpenRC is a machine like any other.
func Contained() bool {
	if Current() != nil {
		return false
	}
	for _, mark := range containerMarks {
		if exists(mark) {
			return true
		}
	}
	// Kubernetes leaves no mark. No machine starts masir as its first process.
	return os.Getenv("KUBERNETES_SERVICE_HOST") != "" || FirstProcess()
}

// FirstProcess reports whether masir is the first process here. A container ends with it,
// so another daemon can't take over from it.
func FirstProcess() bool {
	comm, _ := os.ReadFile(firstProcess)
	return strings.TrimSpace(string(comm)) == "masir"
}
