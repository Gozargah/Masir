package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// processOwner is a process's name and the accounts it runs for: its real uid and its
// effective one.
func processOwner(pid int) (name, real, effective string, ok bool) {
	status, err := os.ReadFile(filepath.Join(procDir, strconv.Itoa(pid), "status"))
	if err != nil {
		return "", "", "", false
	}
	for line := range strings.Lines(string(status)) {
		key, value, _ := strings.Cut(line, ":")
		switch f := strings.Fields(value); {
		case key == "Name":
			name = strings.TrimSpace(value)
		case key == "Uid" && len(f) >= 2:
			return name, f[0], f[1], true
		}
	}
	return "", "", "", false
}
