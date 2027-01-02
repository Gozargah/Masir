// Package client is how a program reaches the masir daemon: finding the socket it
// answers on, dialing it, and starting a background daemon when none answers. The CLI
// and the desktop app share it.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/transport"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Where daemons may answer, where one starts, and where its output goes. Tests point
// them elsewhere.
var (
	sockets      = paths.Sockets
	userSocket   = paths.SocketPath
	configDir    = paths.ConfigDir
	rootIsPerson = paths.RootIsPerson
)

// LiveSocket is where a daemon answers right now: a root daemon's socket if there is
// one, otherwise the socket of a daemon running as this user. Either way the caller
// needs no privileges to reach it.
func LiveSocket() (string, bool) {
	socks, err := sockets()
	if err != nil {
		return "", false
	}
	for _, s := range socks {
		if transport.Alive(s) {
			return s, true
		}
	}
	return "", false
}

// Alive reports whether any daemon answers.
func Alive() bool {
	_, ok := LiveSocket()
	return ok
}

// AliveAt reports whether a daemon answers on sock.
func AliveAt(sock string) bool { return transport.Alive(sock) }

// maxReply is the largest answer a client accepts. A list carries each server's whole
// JSON, so a few thousand servers pass gRPC's 4 MiB default. The daemon on the other end
// is this person's own.
const maxReply = 64 << 20

// DialSocket connects to the daemon on sock, for a caller that knows which daemon it
// means: a root process replacing the service that serves a uid, say. Close the
// connection when done.
func DialSocket(sock string) (*grpc.ClientConn, pb.DaemonServiceClient, error) {
	conn, err := grpc.NewClient("passthrough:///masir-daemon",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return transport.DialContext(ctx, sock)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxReply)))
	if err != nil {
		return nil, nil, err
	}
	return conn, pb.NewDaemonServiceClient(conn), nil
}

// Dial connects to whichever daemon answers. The socket is looked up again on every
// (re)connect: a root daemon taking over from this user's daemon listens somewhere else.
// Close the returned connection when done with it.
func Dial() (*grpc.ClientConn, pb.DaemonServiceClient, error) { return DialWithSource("") }

// DialWithSource labels user-facing calls with a bounded client kind. It does not
// carry identity or change peer authorization.
func DialWithSource(source string) (*grpc.ClientConn, pb.DaemonServiceClient, error) {
	userSock, err := userSocket()
	if err != nil {
		return nil, nil, err
	}
	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			if socks, err := sockets(); err == nil {
				var lastErr error
				for _, s := range socks {
					conn, err := transport.DialContext(ctx, s)
					if err == nil {
						return conn, nil
					}
					lastErr = err
					if ctx.Err() != nil {
						return nil, err
					}
				}
				if lastErr != nil {
					return nil, lastErr
				}
			}
			return transport.DialContext(ctx, userSock)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxReply)),
	}
	if source == "gui" || source == "cli" {
		opts = append(opts, grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, callOpts ...grpc.CallOption) error {
			return invoke(metadata.AppendToOutgoingContext(ctx, "masir-client", source), method, req, reply, cc, callOpts...)
		}))
	}
	conn, err := grpc.NewClient("passthrough:///masir-daemon", opts...)
	if err != nil {
		return nil, nil, err
	}
	return conn, pb.NewDaemonServiceClient(conn), nil
}

// lastWord is the metadata key of LastWord.
const lastWord = "masir-last-word"

// LastWord marks a call as the last thing its program asks for before it ends. The daemon
// refuses a change that still waits for its turn when its caller has gone. Turning masir off
// on quit is the one change that is meant to happen then, so it says so. A daemon from before
// this never refuses one.
func LastWord(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, lastWord, "1")
}

// IsLastWord reports whether the call the daemon is answering was marked with LastWord.
func IsLastWord(ctx context.Context) bool {
	return len(metadata.ValueFromIncomingContext(ctx, lastWord)) > 0
}

// ErrorReason is the masir ErrorInfo reason on a status error, e.g. "ROOT_REQUIRED".
func ErrorReason(err error) string {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.Domain == "masir" {
			return info.Reason
		}
	}
	return ""
}

// Busy is the error of a request that the daemon didn't answer in the time its client gave it.
// It changed nothing that the client knows of, and the daemon is there.
func Busy() error {
	st := status.New(codes.DeadlineExceeded, "masir is busy")
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "BUSY"}); err == nil {
		st = d
	}
	return st.Err()
}

// Start runs bin as a background daemon, as this user, unless something already answers
// (a background daemon or the root service). An idle daemon keeps Xray down until it is
// turned on. The daemon's output goes to masird.log in the config directory.
//
// A start that fails says why: the daemon's exit, or the socket it answered on when that
// isn't the one this command waited for. Waiting out the timeout in silence was how a
// daemon that started correctly looked like one that never started at all.
func Start(ctx context.Context, bin string, idle bool) error {
	if Alive() {
		return nil
	}
	sock, err := startSocket() // where a daemon starts, if none answers
	if err != nil {
		return err
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "masird.log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(bin, daemonArgs(idle)...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the masir daemon: %w", err)
	}
	// The child stays ours to wait on, rather than being released: a daemon that dies at
	// startup is a failure now, not a silent ten-second wait. It outlives this process
	// anyway (detached starts it in its own session).
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	timeout := time.NewTimer(startTimeout)
	defer timeout.Stop()
	tick := time.NewTicker(startPoll)
	defer tick.Stop()
	for {
		if Alive() {
			return nil
		}
		select {
		case err := <-exited:
			return &StartError{Socket: sock, LogPath: logPath, Exited: true, Exit: err,
				Tail: startTail(logPath, startTailLines)}
		case <-timeout.C:
			// Match WaitFor: a daemon that started just after the loop's last
			// Alive check is a success, not a false timeout.
			if _, ok := LiveSocket(); ok {
				return nil
			}
			stopChild(cmd, exited)
			return &StartError{Socket: sock, LogPath: logPath, Timeout: startTimeout,
				Tail: startTail(logPath, startTailLines)}
		case <-ctx.Done():
			stopChild(cmd, exited)
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// daemonArgs is the command line of the daemon Start runs. A root daemon must be told whom
// it serves, and this one serves its caller: a client that is root looks for root's socket.
func daemonArgs(idle bool) []string {
	args := []string{"daemon", "run"}
	if rootIsPerson() {
		args = append(args, "--user", "0")
	}
	if idle {
		args = append(args, "--idle")
	}
	return args
}

// startSocket is where the daemon that Start runs answers.
func startSocket() (string, error) {
	if rootIsPerson() {
		return paths.PrivilegedSocketPath(0), nil
	}
	return userSocket()
}

const (
	// stopGrace is how long a spawned child that has not answered gets to stop
	// on a graceful signal before it is killed.
	stopGrace = 500 * time.Millisecond
	// killWait bounds waiting for a killed child to be reaped.
	killWait = time.Second
)

// stopChild terminates the daemon this Start spawned on a failure or canceled start.
// The success path leaves it detached; the wait goroutine keeps reaping it there.
func stopChild(cmd *exec.Cmd, exited <-chan error) {
	if cmd.Process == nil {
		return
	}
	select {
	case <-exited:
		return
	default:
	}
	_ = terminateProcess(cmd.Process)
	timer := time.NewTimer(stopGrace)
	defer timer.Stop()
	select {
	case <-exited:
		return
	case <-timer.C:
	}
	_ = killProcess(cmd.Process)
	select {
	case <-exited:
	case <-time.After(killWait):
	}
}

const (
	// startPoll is how often the sockets are tried while a daemon starts.
	startPoll = 150 * time.Millisecond
	// startTailLines is how much of the daemon's log a failure carries.
	startTailLines = 8
)

// startTimeout bounds a daemon that neither answers nor exits. A variable so tests
// don't spend ten seconds proving it.
var startTimeout = 10 * time.Second

// WaitFor polls ok until it holds, ctx ends, or timeout passes, in which case it fails
// with the failure text.
func WaitFor(ctx context.Context, ok func() bool, timeout time.Duration, failure string) error {
	if ok() {
		return nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if ok() {
				return nil
			}
			return errors.New(failure)
		case <-tick.C:
			if ok() {
				return nil
			}
		}
	}
}
