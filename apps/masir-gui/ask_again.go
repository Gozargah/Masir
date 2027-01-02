package main

import (
	"errors"
	"log"

	"github.com/Gozargah/Masir/libs/masir-core/command"
)

// askAgainWhatWasUnknown asks once more what a program didn't answer in time. It runs when
// the person looks at the app again, not on a timer.
func (a *app) askAgainWhatWasUnknown() {
	if a.installUnknown && !a.busyUpdate() {
		a.installUnknown = false
		a.detectPackageInstall()
	}
	if a.loginUnknown && !a.loginAsking {
		a.loginUnknown = false
		a.refreshLoginState()
	}
	if a.unitUnknown && !a.serviceActionBlocked() {
		a.unitUnknown = false
		a.serviceBusy = true // the definition may be rewritten, and the service restarted
		a.async(func() {
			err := reconcileUpdatedService()
			a.postUI(func() {
				a.serviceBusy = false
				if err != nil {
					log.Printf("service definition: %v", err)
					a.unitUnknown = errors.Is(err, command.ErrNoAnswer)
				}
			})
		})
	}
}
