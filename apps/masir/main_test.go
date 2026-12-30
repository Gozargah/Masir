package main

import (
	"os"
	"testing"
)

var realRemoteSession = remoteSession

// TestMain has the tests run at the machine itself: whoever starts them may use SSH, and then
// every daemon that a test starts would go on trial.
func TestMain(m *testing.M) {
	remoteSession = func() bool { return false }
	os.Exit(m.Run())
}

// atRealSession is for a test of what counts as remote.
func atRealSession(t *testing.T) {
	t.Helper()
	remoteSession = realRemoteSession
	t.Cleanup(func() { remoteSession = func() bool { return false } })
}
