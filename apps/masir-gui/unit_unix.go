//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// unitLimit bounds asking the service's binary for the definition it carries. Tests shorten it.
var unitLimit = limits.Local

// Seams, so that tests can stand in for the installed service.
var (
	unitPath   = service.DefinitionPath
	unitBinary = service.BinaryPath
)

// serviceDefinitionStale reports whether the installed service definition differs from
// the one the service's binary carries. The app reads both without privileges: the unit
// and the plist are world-readable, and `daemon unit` only prints. The error says the binary
// didn't answer, so nobody knows.
func serviceDefinitionStale() (bool, error) {
	path := unitPath()
	if path == "" {
		return false, nil
	}
	out, err := command.Output(context.Background(), unitLimit, exec.Command(unitBinary(), "daemon", "unit", "--user", strconv.Itoa(os.Getuid())))
	if errors.Is(err, command.ErrNoAnswer) {
		return false, fmt.Errorf("read the service definition: %w", err)
	}
	if err != nil || len(out) == 0 {
		return false, nil // an older service binary without `unit`
	}
	cur, err := os.ReadFile(path)
	return err == nil && string(cur) != string(out), nil
}
