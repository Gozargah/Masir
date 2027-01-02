package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/service"
)

func hostService() rcService {
	return rcService{
		path: service.DefinitionPath(),
		run:  runQuietly,
		// The one question is whether rc.conf turns the service on. Without an answer it is
		// yes: a change that is undone must not take that line away.
		ok: func(name string, args ...string) bool {
			err := command.Run(context.Background(), limits.Local, exec.Command(name, args...))
			return err == nil || errors.Is(err, command.ErrNoAnswer)
		},
		running: func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), limits.Local)
			defer cancel()
			return service.RCRunning(ctx)
		},
	}
}

// runQuietly keeps what rc(8) says about stopping and starting out of masir's own output,
// unless it failed.
func runQuietly(name string, args ...string) error {
	var out strings.Builder
	if err := service.Run(context.Background(), &out, &out, append([]string{name}, args...)...); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return nil
}

func serviceDefinitionPath() string { return service.DefinitionPath() }

// serviceDefinition is the script rc(8) runs for bin serving uid.
func serviceDefinition(bin string, uid int) string { return rcScript(bin, uid) }

func applyServiceDefinition(path, text string, retry bool) error {
	s := hostService()
	s.path = path
	return s.apply(text, retry)
}

func installService(bin, user string) error {
	uid, err := strconv.Atoi(user)
	if err != nil {
		return fail("the service's user must be a uid, not %q", user)
	}
	return hostService().install(rcScript(bin, uid))
}

func uninstallService() error { return hostService().uninstall() }

func restartService() error {
	if elevated() {
		return hostService().restart()
	}
	return asRootDo(restartCommand()...)
}

// restartCommand is what restartService runs as root.
func restartCommand() []string {
	return []string{"service", service.RCName, rcRestartVerb(hostService().running())}
}
