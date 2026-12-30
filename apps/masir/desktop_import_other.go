//go:build !darwin && !linux && !windows

package main

import "errors"

var errNoDesktopApp = errors.New("there is no Masir desktop app for this OS")

func stopOfflineService() error { return errNoDesktopApp }

func startOfflineService() error { return errNoDesktopApp }
