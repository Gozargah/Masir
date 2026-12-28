//go:build !windows

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The service manager is done once it has started the process. No command may say that the
// service runs before its daemon has answered: after a rollback above all, a daemon that
// crashes at boot is what the person is trying to get away from.
func TestServiceCommandsWaitForTheDaemonToAnswer(t *testing.T) {
	_, bin := writeRollbackFixture(t)
	oldElevated, oldPath, oldStop, oldLabel := elevated, serviceBinaryPath, stopServiceForInstallFn, labelServiceBinary
	oldSupported, oldPreflight, oldSocket := serviceIsSupported, preflightGeoForInstall, liveDaemonSocket
	oldCopy, oldInstall := installBinaryFn, installServiceFn
	t.Cleanup(func() {
		elevated, serviceBinaryPath, stopServiceForInstallFn, labelServiceBinary = oldElevated, oldPath, oldStop, oldLabel
		serviceIsSupported, preflightGeoForInstall, liveDaemonSocket = oldSupported, oldPreflight, oldSocket
		installBinaryFn, installServiceFn = oldCopy, oldInstall
	})
	serviceBinaryPath = func() string { return bin }
	stopServiceForInstallFn = func() (bool, error) { return false, nil }
	labelServiceBinary = func(string) error { return nil }
	serviceIsSupported = func() bool { return true }
	preflightGeoForInstall = func(string) error { return nil }
	liveDaemonSocket = func() (string, bool) { return "", false }
	installBinaryFn = func(string) (string, error) { return bin, nil }
	installServiceFn = func(string, string) error { return nil }

	const uid = "4000000" // nobody's: enable looks for a daemon that serves it
	for _, tc := range []struct {
		name, done string
		user       string // the uid the wait is given
		root       bool
		run        func(args) error
	}{
		{name: "start", done: "The masir service is running.", run: daemonStart},
		{name: "restart", done: "Service restarted.", run: daemonRestart},
		{name: "label", done: "is labeled for SELinux and the service restarted.", root: true, run: daemonLabel},
		{name: "rollback", done: "The previous masir version is running.", root: true, run: daemonRollback},
		{name: "enable", done: "masir is installed as a system service. It starts at boot", root: true, user: uid,
			run: func(args) error { return daemonEnable(args{flags: map[string][]string{"user": {uid}}}) }},
	} {
		for _, silent := range []bool{true, false} { // whether a password will be asked for
			t.Run(tc.name, func(t *testing.T) {
				withService(t, false, silent, func() error { return nil })
				elevated = func() bool { return tc.root }
				var waited []string
				waitServiceReadyFn = func(user string) error {
					waited = append(waited, user)
					return errors.New("no answer")
				}
				run := func() (out string, code int) {
					out = printed(t, func() {
						if err := tc.run(args{}); err != nil {
							code = report(err)
						}
					})
					return out, code
				}
				out, code := run()
				if code != 1 || strings.Contains(out, tc.done) || !strings.Contains(out, "hasn't answered yet") || !strings.Contains(out, "Its log is in ") {
					t.Errorf("without an answer: exit %d\n%s", code, out)
				}
				if len(waited) != 1 || waited[0] != tc.user {
					t.Errorf("waited for %q, want once for %q", waited, tc.user)
				}
				waitServiceReadyFn = func(string) error { return nil }
				if out, code = run(); code != 0 || !strings.Contains(out, tc.done) {
					t.Errorf("with an answer: exit %d\n%s", code, out)
				}
			})
		}
	}
}

func TestQuittingTheWaitForTheServiceIsNotAFailure(t *testing.T) {
	for _, silent := range []bool{true, false} {
		withService(t, false, silent, func() error { return nil })
		waitServiceReadyFn = func(string) error { return context.Canceled }
		out := printed(t, func() {
			if code := report(daemonStart(args{})); code != 130 {
				t.Errorf("exit %d, want 130", code)
			}
		})
		if strings.Contains(out, "Couldn't") {
			t.Errorf("out:\n%s", out)
		}
	}
}

// Root's own sockets are never the service's. The app's permission prompt names no user at
// all when it starts the service, so the installed definition has to.
func TestTheServiceIsFoundByTheUidItServes(t *testing.T) {
	dir := t.TempDir()
	unit, plist := filepath.Join(dir, "unit"), filepath.Join(dir, "plist")
	for path, text := range map[string]string{
		unit:  "[Service]\nExecStart=/usr/local/lib/masir/masir daemon run --user 1000\nRestart=on-failure\n",
		plist: "<string>run</string>\n    <string>--user</string>\n    <string>501</string>\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{unit: "1000", plist: "501", filepath.Join(dir, "none"): "", "": ""} {
		if got := definedUser(path); got != want {
			t.Errorf("definedUser(%q) = %q, want %q", path, got, want)
		}
	}

	old := elevated
	t.Cleanup(func() { elevated = old })
	elevated = func() bool { return true }
	if got, want := serviceSocket("4000000"), paths.PrivilegedSocketPath(4000000); got != want {
		t.Errorf("as root: %s, want %s", got, want)
	}
	elevated = func() bool { return false }
	if got, want := serviceSocket(""), paths.PrivilegedSocketPath(os.Getuid()); got != want {
		t.Errorf("as the person: %s, want %s", got, want)
	}
}

type answeringDaemon struct {
	pb.UnimplementedDaemonServiceServer
}

func (answeringDaemon) GetStatus(context.Context, *pb.GetStatusRequest) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{}}, nil
}

// The daemon opens its socket before it has loaded anything, so accepting a connection
// proves nothing.
func TestAnOpenSocketIsNotYetAnAnswer(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "mr") // short: unix socket paths are
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	if answersAt(sock) {
		t.Error("a missing socket answered")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if answersAt(sock) {
		t.Error("a socket that nobody serves answered")
	}
	srv := grpc.NewServer()
	pb.RegisterDaemonServiceServer(srv, answeringDaemon{})
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	if !answersAt(sock) {
		t.Error("a serving daemon didn't answer")
	}
}
