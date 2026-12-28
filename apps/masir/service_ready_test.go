//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/transport"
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

	oldElevated, oldDefinition := elevated, serviceDefinitionPathFn
	t.Cleanup(func() { elevated, serviceDefinitionPathFn = oldElevated, oldDefinition })
	t.Setenv("SUDO_UID", "77") // `sudo -u` leaves the caller's behind, which says nothing about the service
	own := filepath.Join(dir, "own")
	if err := os.WriteFile(own, fmt.Appendf(nil, "ExecStart=masir daemon run --user %d\n", os.Getuid()), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		root       bool
		user, path string
		want       int
	}{
		{"root, told", true, "4000000", unit, 4000000},
		{"root, from the definition", true, "", unit, 1000},
		{"root, from sudo", true, "", "", 77},
		{"the person it serves", false, "", own, os.Getuid()},
		{"a person, no uid in the definition", false, "", "", os.Getuid()},
		{"somebody else", false, "", unit, 1000},
	} {
		elevated = func() bool { return tc.root }
		serviceDefinitionPathFn = func() string { return tc.path }
		if got, want := serviceSocket(tc.user), paths.PrivilegedSocketPath(tc.want); got != want {
			t.Errorf("%s: %s, want %s", tc.name, got, want)
		}
	}
}

// The service talks only to the user it serves and to root. Anybody else who may use sudo
// can restart it, and learns that it runs from being turned away.
func TestAServiceThatTurnsThisUserAwayRuns(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is never turned away")
	}
	dir, err := os.MkdirTemp("/tmp", "mr") // short: unix socket paths are
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	if serviceAnswersAt(sock, false) {
		t.Error("a missing socket answered")
	}
	l, err := transport.Listen(sock, transport.Peer{UID: os.Getuid() + 1})
	if err != nil {
		t.Fatal(err)
	}
	if serviceAnswersAt(sock, false) {
		t.Error("a daemon that is booting answered")
	}
	srv := grpc.NewServer()
	pb.RegisterDaemonServiceServer(srv, answeringDaemon{})
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	if !serviceAnswersAt(sock, false) {
		t.Error("a daemon that serves somebody else looks dead")
	}
	if serviceAnswersAt(sock, true) {
		t.Error("being turned away counted as an answer for the user it serves")
	}
}

// A daemon that dies closes the connections it hadn't accepted, too.
func TestACrashIsNotBeingTurnedAway(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "mr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false) // nor does a crash remove it
	time.AfterFunc(200*time.Millisecond, func() { l.Close() })
	if serviceAnswersAt(sock, false) {
		t.Error("a daemon that crashed at boot answered")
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
