package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/transport"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

var errRealDaemon = errors.New("a test may not reach the daemon of this machine")

// No test may reach the daemon of this machine: it answers with what is real, and does what
// it is told. The only daemon a test finds is the client it put in cachedClient, unless it
// sets these hooks itself. And whatever a command does, no connection to a real daemon's
// socket is made.
func TestMain(m *testing.M) {
	daemonAliveFn = func() bool { return cachedClient != nil }
	daemonDial = func() (pb.DaemonServiceClient, error) {
		if cachedClient == nil {
			return nil, errors.New("this test has no daemon")
		}
		return cachedClient, nil
	}
	daemonEnsure = func(bool) error { return errors.New("this test starts no daemon") }
	if !nativeFixture() {
		own, _ := paths.Sockets() // now, before a test moves the home directory
		transport.Refuse = func(endpoint string) error {
			if slices.Contains(own, endpoint) || endpoint == paths.PrivilegedSocketPath(os.Getuid()) ||
				strings.HasPrefix(endpoint, paths.PrivilegedRunDir) {
				return errRealDaemon
			}
			return nil
		}
	}
	os.Exit(m.Run())
}

// nativeFixture reports the one run that may reach a real daemon: the native service test of
// a disposable CI machine, which installs a service of its own, and the children it starts.
// On macOS those run under sudo with only the variables the test names, so the child is
// known by its own variable. Both refuse to run anywhere else.
func nativeFixture() bool {
	return os.Getenv("GITHUB_ACTIONS") == "true" &&
		(os.Getenv("MASIR_OFFLINE_NATIVE") == "1" || os.Getenv("MASIR_NATIVE_CHILD") != "")
}

func TestOnlyTheNativeFixtureMayReachADaemon(t *testing.T) {
	for _, tc := range []struct {
		actions, native, child string
		want                   bool
	}{
		{"", "", "", false},
		{"true", "", "", false},          // any other test in CI
		{"", "1", "", false},             // a person's machine, whatever is set
		{"", "", "stop-error", false},    // the same
		{"true", "1", "", true},          // the native service test
		{"true", "", "stop-error", true}, // its child under sudo, which gets no other variable
	} {
		t.Setenv("GITHUB_ACTIONS", tc.actions)
		t.Setenv("MASIR_OFFLINE_NATIVE", tc.native)
		t.Setenv("MASIR_NATIVE_CHILD", tc.child)
		if got := nativeFixture(); got != tc.want {
			t.Errorf("GITHUB_ACTIONS=%q MASIR_OFFLINE_NATIVE=%q MASIR_NATIVE_CHILD=%q: %v, want %v", tc.actions, tc.native, tc.child, got, tc.want)
		}
	}
}

func TestNoTestReachesTheDaemonOfThisMachine(t *testing.T) {
	socks, err := paths.Sockets()
	if err != nil {
		t.Fatal(err)
	}
	for _, sock := range append(socks, paths.PrivilegedSocketPath(0), serviceSocket("")) {
		if _, err := transport.DialContext(context.Background(), sock); !errors.Is(err, errRealDaemon) {
			t.Errorf("connects to %s: %v", sock, err)
		}
	}
	if daemonAlive() || serviceAliveFn() {
		t.Error("finds a daemon")
	}

	// Without a service, these start a daemon in the background.
	oldInstalled, oldEnsure, oldAlive, oldClient := serviceIsInstalled, daemonEnsure, daemonAliveFn, cachedClient
	t.Cleanup(func() {
		serviceIsInstalled, daemonEnsure, daemonAliveFn, cachedClient = oldInstalled, oldEnsure, oldAlive, oldClient
	})
	serviceIsInstalled = func() bool { return false }
	started := 0
	daemonEnsure = func(idle bool) error {
		if idle {
			t.Error("starts it idle")
		}
		started++
		return nil
	}
	running := false
	daemonAliveFn = func() bool { return running }
	for name, command := range map[string]func(args) error{"start": daemonStart, "restart": daemonRestart} {
		started = 0
		if _, err := captureCommandOutput(t, func() error { return command(args{}) }); err != nil || started != 1 {
			t.Errorf("%s: started %d times, %v", name, started, err)
		}
	}
}
