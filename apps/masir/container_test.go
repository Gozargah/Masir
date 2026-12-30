package main

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// inContainer makes masir think that it runs from a container image; first says whether
// the daemon is what the container runs.
func inContainer(t *testing.T, first bool) {
	t.Helper()
	contained, isFirst, client, current := containedFn, firstProcessFn, cachedClient, version
	t.Cleanup(func() { containedFn, firstProcessFn, cachedClient, version = contained, isFirst, client, current })
	containedFn = func() bool { return true }
	firstProcessFn = func() bool { return first }
	version = "0.1.14"
}

func TestAContainerIsNotUpdatedFromInside(t *testing.T) {
	inContainer(t, true)
	d := &channelUpdateDaemon{release: &pb.ReleaseInfo{CurrentVersion: "0.1.14", LatestVersion: "v0.1.15", Available: true}}
	cachedClient = d
	var err error
	printed(t, func() { err = cmdUpdate(args{flags: map[string][]string{"yes": {"true"}}}) })
	if ue, ok := asUserError(err); !ok || !strings.Contains(ue.advice.text, "image") {
		t.Errorf("update: %v, want advice about the image", err)
	}
	printed(t, func() { err = cmdUpdate(args{flags: map[string][]string{"check": {"true"}}}) })
	if err != nil {
		t.Errorf("a check only asks: %v", err)
	}
	if len(d.startReqs) != 0 {
		t.Errorf("the daemon was asked to update: %v", d.startReqs)
	}
}

// Taking over from the container's first process would end the container.
func TestTheContainersOwnDaemonIsNotReplaced(t *testing.T) {
	inContainer(t, true)
	cachedClient = &channelUpdateDaemon{}
	start := startElevatedDaemonFn
	t.Cleanup(func() { startElevatedDaemonFn = start })
	startElevatedDaemonFn = func(string, bool, *os.File) error {
		t.Error("started a second daemon")
		return nil
	}
	ue, ok := asUserError(ensurePrivileged(tunNeedsPrivilege))
	if !ok || !slices.Contains(ue.advice.cmds, "masir connect --proxy") {
		t.Errorf("got %+v, want the way without root", ue)
	}

	d := &shutdownDaemon{}
	installed, alive, dialed := serviceIsInstalled, daemonAliveFn, daemonDial
	t.Cleanup(func() { serviceIsInstalled, daemonAliveFn, daemonDial = installed, alive, dialed })
	serviceIsInstalled = func() bool { return false }
	daemonAliveFn = func() bool { return true }
	daemonDial = func() (pb.DaemonServiceClient, error) { return d, nil }
	if ue, ok := asUserError(daemonRestart(args{})); !ok || !strings.Contains(ue.advice.text, "container") || d.stopped {
		t.Errorf("restart: %+v, stopped %v; want advice and a running daemon", ue, d.stopped)
	}
}

func TestContainerAdviceNamesNoService(t *testing.T) {
	inContainer(t, false)
	ue, ok := asUserError(sudoFailure(exec.ErrNotFound))
	if !ok {
		t.Fatal("no advice without sudo")
	}
	needsRoot, err := status.New(codes.FailedPrecondition, "tun mode needs the daemon to run as root").
		WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "ROOT_REQUIRED"})
	if err != nil {
		t.Fatal(err)
	}
	for _, adv := range []advice{ue.advice, explain("app/proxyman/inbound: failed to start proxy > operation not permitted |"),
		explain("app/proxyman/inbound: failed to start proxy > no such file or directory |"), actionAdvice(needsRoot.Err())} {
		if text := adv.text + strings.Join(adv.cmds, " "); strings.Contains(text, "daemon enable") || !strings.Contains(text, "--proxy") {
			t.Errorf("advice in a container: %q", text)
		}
	}
}

type shutdownDaemon struct {
	pb.DaemonServiceClient
	stopped bool
}

func (d *shutdownDaemon) Shutdown(context.Context, *pb.ShutdownRequest, ...grpc.CallOption) (*pb.ShutdownResponse, error) {
	d.stopped = true
	return &pb.ShutdownResponse{}, nil
}
