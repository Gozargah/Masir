package main

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

func hostService() rcService {
	return rcService{
		path:    service.DefinitionPath(),
		run:     runQuietly,
		ok:      func(name string, args ...string) bool { return exec.Command(name, args...).Run() == nil },
		running: func() bool { return service.RCRunning(context.Background()) },
	}
}

// runQuietly keeps what rc(8) says about stopping and starting out of masir's own output,
// unless it failed.
func runQuietly(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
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
