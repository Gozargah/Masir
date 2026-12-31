package main

import (
	"errors"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
)

// Replaceable in tests so they never touch the machine they run on.
var (
	findLeftover    = leftover.Look
	cleanupLeftover = masird.RemoveLeftover
)

// daemonCleanup removes what a killed daemon left in the system's network. It refuses while
// a daemon uses it, whatever the masir that asked for permission saw before the password.
func daemonCleanup(args) error {
	if !elevated() {
		return elevate("daemon", "cleanup")
	}
	if err := cleanupLeftover(appCtx); err != nil {
		return ownError{err}
	}
	return nil
}

// removeLeftover says what a killed daemon broke and repairs it, as root.
func removeLeftover(left leftover.Found) error {
	ui.Warn(left.Problem())
	done := "Removed what the killed masir left."
	if left.DNS {
		done += " Name lookups use the network's own DNS again."
	}
	cleanup := []string{"daemon", "cleanup"}
	return elevatedStep(thisMasir(cleanup), "Removing it", "Couldn't remove it", done, func() error {
		if err := elevate(cleanup...); err != nil {
			return err
		}
		if findLeftover(appCtx).Any() {
			return errors.New("it is still there")
		}
		return nil
	})
}

func warnLeftover(left leftover.Found) {
	if left.Any() {
		ui.Warn(left.Problem() + " " + leftover.Fix)
	}
}

func addLeftover(out map[string]any, left leftover.Found) {
	if left.Any() {
		out["leftover"] = map[string]any{"dns": left.DNS, "routes": left.Routes, "problem": left.Problem(), "fix": leftover.Fix}
	}
}
