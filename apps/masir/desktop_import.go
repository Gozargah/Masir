package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
)

// daemonImportDesktop runs from the new bundled CLI, so old services need no new
// RPC support. It never downloads components and the installer verifies its own
// embedded release keys; the GUI cannot supply a key or a privileged target path.
func daemonImportDesktop(a args) error {
	user, source := a.str("user"), a.str("from")
	if user == "" {
		user = currentUser()
	}
	if source == "" {
		return errors.New("missing desktop component directory")
	}
	if !elevated() {
		return elevate("daemon", "import-desktop", "--user", user, "--from", source)
	}
	// The password was accepted: the app leaves "Enter Password…".
	fmt.Println("authorized")
	ctx, cancel := context.WithTimeout(appCtx, 4*time.Minute)
	defer cancel()
	stop, resume := heldRestart(user, stopOfflineService, func() error {
		if err := service.EnsureBinaryReady(service.BinaryPath()); err != nil {
			return err
		}
		return startOfflineService()
	})
	return masird.InstallDesktopOffline(ctx, source, user, version, stop, resume)
}

// heldRestart holds traffic from stop until the service runs again, and lets it go when
// the service can't be stopped or started.
func heldRestart(user string, stop, resume func() error) (heldStop, heldResume func() error) {
	release := func() {}
	letGo := func(err error) error {
		if err != nil {
			release()
		}
		return err
	}
	return func() error {
			release = holdTrafficFn(user)
			return letGo(stop())
		}, func() error {
			return letGo(resume())
		}
}
