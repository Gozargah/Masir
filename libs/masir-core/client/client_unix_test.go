//go:build !windows

package client

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type fakeDaemon struct {
	pb.UnimplementedDaemonServiceServer
}

func (fakeDaemon) GetXrayVersion(context.Context, *pb.GetXrayVersionRequest) (*pb.GetXrayVersionResponse, error) {
	return &pb.GetXrayVersionResponse{Version: "v1.2.3"}, nil
}

// ListSubscriptions answers with one long list, as an aggregator's subscription gives.
func (fakeDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest) (*pb.ListSubscriptionsResponse, error) {
	sub := &pb.Subscription{Id: "s"}
	for i := range 10000 {
		id := strconv.Itoa(i)
		sub.Configs = append(sub.Configs, &pb.SubscriptionConfig{
			Id: id, Name: "Server " + id, Protocol: "vless", Address: id + ".example.com", Port: 443, Network: "tcp", Security: "reality",
			OutboundJson: `{"protocol":"vless","settings":{"vnext":[{"address":"` + id + `.example.com","port":443,"users":[{"id":"b831381d-6324-4d53-ad4f-8cda48b30811","encryption":"none","flow":"xtls-rprx-vision"}]}]},"streamSettings":{"network":"tcp","security":"reality","realitySettings":{"serverName":"www.example.com","fingerprint":"chrome","publicKey":"jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0","shortId":"0123456789abcdef","spiderX":"/"}}}`,
		})
	}
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{sub}}, nil
}

// serve answers on a socket of its own, which is the only one the client looks at.
func serve(t *testing.T) (func(), string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mc") // short: unix socket paths are
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := dir + "/daemon.sock"
	oldSockets, oldUser := sockets, userSocket
	sockets = func() ([]string, error) { return []string{sock}, nil }
	userSocket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { sockets, userSocket = oldSockets, oldUser })
	l, srv := listen(t, sock)
	return func() { l.Close(); srv.Stop() }, sock
}

// listen returns the listener as well as the server: closing the listener is what
// makes the socket unreachable, and Stop alone can race with the Serve goroutine.
func listen(t *testing.T, sock string) (net.Listener, *grpc.Server) {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterDaemonServiceServer(srv, fakeDaemon{})
	go srv.Serve(l)
	t.Cleanup(func() { l.Close(); srv.Stop() })
	return l, srv
}

func TestDialReachesTheLiveDaemon(t *testing.T) {
	serve(t)
	if !Alive() {
		t.Fatal("the daemon answers, but Alive says it doesn't")
	}
	conn, c, err := Dial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := c.GetXrayVersion(ctx, &pb.GetXrayVersionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "v1.2.3" {
		t.Fatalf("version = %q", res.Version)
	}
}

// Every list carries each server's whole JSON, so a long one is over gRPC's 4 MiB default.
func TestALongServerListLoads(t *testing.T) {
	_, sock := serve(t)
	for name, dial := range map[string]func() (*grpc.ClientConn, pb.DaemonServiceClient, error){
		"Dial":       func() (*grpc.ClientConn, pb.DaemonServiceClient, error) { return DialWithSource("gui") },
		"DialSocket": func() (*grpc.ClientConn, pb.DaemonServiceClient, error) { return DialSocket(sock) },
	} {
		conn, c, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := len(res.Subscriptions[0].Configs); n != 10000 {
			t.Fatalf("%s: %d servers", name, n)
		}
	}
}

func TestDialSurvivesTheDaemonRestarting(t *testing.T) {
	stop, sock := serve(t)
	conn, c, err := Dial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stop()
	if Alive() {
		t.Fatal("Alive after the daemon stopped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := c.GetXrayVersion(ctx, &pb.GetXrayVersionRequest{}); status.Code(err) == codes.OK {
		t.Fatal("a call succeeded with no daemon")
	}

	os.Remove(sock)
	listen(t, sock)

	// The same client redials on its own once a daemon answers again.
	deadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := c.GetXrayVersion(ctx, &pb.GetXrayVersionRequest{}, grpc.WaitForReady(true))
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client never reconnected: %v", err)
		}
	}
}

func TestErrorReasonIgnoresPlainErrors(t *testing.T) {
	if r := ErrorReason(status.Error(codes.Internal, "boom")); r != "" {
		t.Fatalf("reason = %q", r)
	}
}

func TestWaitForGivesUp(t *testing.T) {
	err := WaitFor(context.Background(), func() bool { return false }, 200*time.Millisecond, "never")
	if err == nil || err.Error() != "never" {
		t.Fatalf("err = %v", err)
	}
}

// startAround points the client at temporary sockets and a temporary config directory,
// so Start never finds a real daemon or writes over a real log.
func startAround(t *testing.T, socks ...string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ms") // short: unix socket paths are
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	oldSockets, oldUser, oldConfig, oldTimeout := sockets, userSocket, configDir, startTimeout
	t.Cleanup(func() { sockets, userSocket, configDir, startTimeout = oldSockets, oldUser, oldConfig, oldTimeout })
	sockets = func() ([]string, error) { return socks, nil }
	userSocket = func() (string, error) { return dir + "/daemon.sock", nil }
	configDir = func() (string, error) { return dir, nil }
	return dir
}

// script writes a shell script that stands in for masir, and returns its path.
// A freshly created executable can spend a noticeable moment in host malware
// scanning before its first run; warm it behind a guard so Start sees its real
// behavior immediately.
func script(t *testing.T, body string) string {
	t.Helper()
	path := t.TempDir() + "/masir"
	guard := "if [ \"${MASIR_TEST_WARM_SCRIPT:-}\" = 1 ]; then exit 0; fi\n"
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+guard+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	warm := exec.Command(path)
	warm.Env = append(os.Environ(), "MASIR_TEST_WARM_SCRIPT=1")
	if err := warm.Run(); err != nil {
		t.Fatalf("warm test script: %v", err)
	}
	return path
}

// A daemon that dies at startup is reported when it dies, with its exit status — not as
// a silent ten-second timeout that blames the log.
func TestStartReportsADaemonThatDiesAtStartup(t *testing.T) {
	dir := startAround(t) // no socket: nothing answers anywhere
	startTimeout = 10 * time.Second

	began := time.Now()
	err := Start(context.Background(), script(t, "exit 7"), true)
	took := time.Since(began)

	var se *StartError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a *StartError", err)
	}
	if se.Exit == nil {
		t.Fatalf("didn't report the daemon's exit: %v", err)
	}
	if !se.Exited {
		t.Fatal("reported a timeout for a daemon that exited")
	}
	if se.LogPath != dir+"/masird.log" {
		t.Fatalf("log = %q, want %q", se.LogPath, dir+"/masird.log")
	}
	if took > 2*time.Second {
		t.Fatalf("waited %s for a daemon that was already gone", took)
	}
}

// A daemon that stays up but never binds still fails, and its own words — not just the
// log's path — come with the failure.
func TestStartCarriesWhatTheDaemonWrote(t *testing.T) {
	dir := startAround(t)
	startTimeout = 400 * time.Millisecond

	err := Start(context.Background(), script(t, `echo "boom: cannot listen" >&2; exec sleep 1`), true)

	var se *StartError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a *StartError", err)
	}
	if se.Timeout == 0 {
		t.Fatalf("reported an exit, not a timeout: %v", err)
	}
	if !strings.Contains(se.Detail(), "boom: cannot listen") {
		t.Fatalf("detail = %q, want the daemon's line", se.Detail())
	}
	if se.LogPath != dir+"/masird.log" {
		t.Fatalf("log = %q", se.LogPath)
	}
}

// A daemon that answers on a socket this command didn't start is still a daemon that
// answers: the start succeeds, and the caller dials the live socket as usual.
func TestStartAcceptsADaemonThatAnswersElsewhere(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ms")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	live := dir + "/live.sock"

	oldSockets, oldUser, oldConfig, oldTimeout := sockets, userSocket, configDir, startTimeout
	t.Cleanup(func() { sockets, userSocket, configDir, startTimeout = oldSockets, oldUser, oldConfig, oldTimeout })
	sockets = func() ([]string, error) { return []string{live}, nil }
	userSocket = func() (string, error) { return dir + "/daemon.sock", nil }
	configDir = func() (string, error) { return dir, nil }
	startTimeout = 3 * time.Second

	// The daemon appears a moment after this command looked, as a takeover's does.
	ready := make(chan struct{})
	go func() {
		time.Sleep(200 * time.Millisecond)
		l, err := net.Listen("unix", live)
		if err != nil {
			t.Errorf("listen: %v", err)
			close(ready)
			return
		}
		close(ready)
		<-time.After(time.Second)
		l.Close()
	}()

	began := time.Now()
	if err := Start(context.Background(), script(t, "exec sleep 2"), true); err != nil {
		t.Fatalf("Start = %v, want the daemon that answered on %s", err, live)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("Start took %s", took)
	}
	<-ready
}

func waitPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file not written: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A daemon that starts answering just as the timeout fires is a successful start,
// not a timeout error that prompts callers to spawn a duplicate daemon.
func TestStartTimeoutSucceedsWhenADaemonAnswers(t *testing.T) {
	dir := startAround(t)
	live := filepath.Join(dir, "live.sock")
	l, err := net.Listen("unix", live)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// The initial Alive and loop-top Alive see nothing; the timeout recheck sees
	// the live socket, like a daemon that appeared at the boundary.
	calls := 0
	oldSockets := sockets
	sockets = func() ([]string, error) {
		calls++
		if calls >= 3 {
			return []string{live}, nil
		}
		return nil, nil
	}
	t.Cleanup(func() { sockets = oldSockets })
	startTimeout = 80 * time.Millisecond // < startPoll: no tick fires

	pidFile := filepath.Join(dir, "pid")
	err = Start(context.Background(), script(t, "echo $$ > "+pidFile+"\nexec sleep 5"), true)
	if pid, e := os.ReadFile(pidFile); e == nil {
		if p, e := strconv.Atoi(strings.TrimSpace(string(pid))); e == nil {
			t.Cleanup(func() { _ = syscall.Kill(p, syscall.SIGKILL) })
		}
	}
	if err != nil {
		t.Fatalf("Start = %v, want success while %s accepts connections", err, live)
	}
}

// A spawned daemon that never answers must not outlive the failed Start.
func TestStartTimeoutStopsSpawnedChild(t *testing.T) {
	dir := startAround(t)
	startTimeout = 300 * time.Millisecond
	pidFile := filepath.Join(dir, "pid")
	err := Start(context.Background(), script(t, "echo $$ > "+pidFile+"\nexec sleep 5"), true)
	var se *StartError
	if !errors.As(err, &se) || se.Timeout == 0 {
		t.Fatalf("err = %v, want a timeout *StartError", err)
	}
	pid := waitPidFile(t, pidFile)
	if killErr := syscall.Kill(pid, 0); !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("spawned child %d is still alive after timeout: %v", pid, killErr)
	}
}

func TestStartCancellationStopsSpawnedChild(t *testing.T) {
	dir := startAround(t)
	startTimeout = 5 * time.Second
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) != "" {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	err := Start(ctx, script(t, "echo $$ > "+pidFile+"\nexec sleep 5"), true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	pid := waitPidFile(t, pidFile)
	if killErr := syscall.Kill(pid, 0); !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("spawned child %d is still alive after cancellation: %v", pid, killErr)
	}
}

// A root daemon refuses to start without knowing whom it serves, and a root client waits
// on root's socket: the two have to name the same uid.
func TestRootStartsADaemonThatServesRoot(t *testing.T) {
	old := rootIsPerson
	t.Cleanup(func() { rootIsPerson = old })

	rootIsPerson = func() bool { return true }
	if got := strings.Join(daemonArgs(true), " "); got != "daemon run --user 0 --idle" {
		t.Errorf("as root: %q", got)
	}
	if sock, err := startSocket(); err != nil || sock != paths.PrivilegedSocketPath(0) {
		t.Errorf("as root it waits on %s, %v", sock, err)
	}
	rootIsPerson = func() bool { return false }
	if got := strings.Join(daemonArgs(false), " "); got != "daemon run" {
		t.Errorf("as a user: %q", got)
	}
}
