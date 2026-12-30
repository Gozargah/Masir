//go:build !linux

package service

// Output is empty off Linux, where the service's log is always in one place.
func Output() string { return "" }

// StopSelf has nothing to ask: launchd and the Windows service manager leave a service
// that exited cleanly stopped.
func StopSelf() bool { return false }

// Contained and FirstProcess are about Linux containers.
func Contained() bool    { return false }
func FirstProcess() bool { return false }
