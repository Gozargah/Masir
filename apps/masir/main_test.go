package main

import (
	"errors"
	"os"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// No test may reach the daemon of this machine: it answers with what is real, and does what
// it is told. The only daemon a test finds is the client it put in cachedClient, unless it
// sets these hooks itself.
func TestMain(m *testing.M) {
	daemonAliveFn = func() bool { return cachedClient != nil }
	daemonDial = func() (pb.DaemonServiceClient, error) {
		if cachedClient == nil {
			return nil, errors.New("this test has no daemon")
		}
		return cachedClient, nil
	}
	daemonEnsure = func(bool) error { return errors.New("this test starts no daemon") }
	os.Exit(m.Run())
}
