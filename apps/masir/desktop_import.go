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
	stop, resume, finish := heldRestart(user, stopOfflineService, func() error {
		if err := service.EnsureBinaryReady(service.BinaryPath()); err != nil {
			return err
		}
		return startOfflineService()
	})
	return finish(masird.InstallDesktopOffline(ctx, source, user, version, stop, resume))
}

// heldRestart holds traffic from stop until the service runs again. finish lets it go when
// the import failed without that, whichever step it was.
func heldRestart(user string, stop, resume func() error) (heldStop, heldResume func() error, finish func(error) error) {
	release, resumed := func() {}, false
	heldStop = func() error {
		release = holdTrafficFn(user)
		return stop()
	}
	heldResume = func() error {
		err := resume()
		resumed = err == nil
		return err
	}
	finish = func(err error) error {
		if err != nil && !resumed {
			release()
		}
		return err
	}
	return heldStop, heldResume, finish
}
