// Package daemon is masir's daemon: it owns Xray, settings, rules and subscriptions,
// and serves them over gRPC on a local socket. The masir CLI runs it with
// `masir daemon run`, so masir ships as a single executable.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-core/transport"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/hold"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/server"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/wintun"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Options configure a daemon run.
type Options struct {
	// User is who a root daemon serves (name or uid); empty means the account behind sudo or doas.
	User string
	// Idle starts with masir off and Xray down until a client turns it on, as the CLI
	// starts the daemon for other work (subscriptions, rules, updates).
	Idle bool
	// Version is reported in status and compared against releases by the updater.
	Version string
	// Context stops the daemon when done, as a Windows service stop does; nil means
	// it runs until a signal or a client stops it.
	Context context.Context
	// NoReexec makes Run return ErrRestart after an update instead of starting the new
	// binary itself, for a supervisor (the Windows service manager) to restart it.
	NoReexec bool
}

// StartsTunnel reports whether a privileged daemon that starts with the files in dir brings
// the tunnel up.
func StartsTunnel(dir string) (bool, error) {
	st, err := store.Load(dir)
	return err == nil && st.Settings.Power && st.Settings.Tun, err
}

// ErrRestart means an update installed a new binary that should now be started.
var ErrRestart = errors.New("restart into the updated binary")

// Run serves until a signal or a client stops the daemon. After an update installs a
// new binary, Run doesn't return: it starts the new binary in place of this process.
func Run(opts Options) error {
	if opts.Version != "" {
		server.Version = opts.Version
	}
	// Recorded now: after an update replaces the binary, Linux would report the old,
	// deleted file instead.
	self, _ := os.Executable()
	parent := opts.Context
	if parent == nil {
		parent = context.Background()
	}
	restart, stillIdle, err := run(parent, opts.User, opts.Idle)
	if err != nil || !restart {
		return err
	}
	if opts.NoReexec {
		return ErrRestart
	}
	log.Println("starting the new version")
	args := os.Args
	if !stillIdle { // masir was turned on since; the new version must not start idle
		args = withoutIdle(args)
	}
	return reexec(self, args)
}

// withoutIdle drops the -idle flag from a command line.
func withoutIdle(args []string) []string {
	out := []string{}
	for _, a := range args {
		if a != "-idle" && a != "--idle" && a != "-idle=true" && a != "--idle=true" {
			out = append(out, a)
		}
	}
	return out
}

// run serves until asked to stop. It reports whether to start the binary again, after
// an update installed a new one (by then the TUN and proxy are torn down), and whether
// the daemon was still idle.
func run(parent context.Context, userFlag string, idle bool) (restart, stillIdle bool, err error) {
	// Every attempt leaves a timestamped line, so a start that failed before "serving"
	// is visible instead of the log opening mid-flight at the first takeover.
	starting := fmt.Sprintf("starting: user=%q idle=%v %s", userFlag, idle, identity.Process())
	log.Print(starting)
	self, _ := os.Executable() // now, as in Run
	defer func() {
		if err != nil {
			log.Printf("stopped: %v", err)
		}
	}()
	id, err := identity.Resolve(userFlag)
	if err != nil {
		return false, false, err
	}
	dir, err := configDir(id)
	if err != nil {
		return false, false, err
	}
	if tidyOutput(dir, id) {
		log.Print(starting) // it went with the old log
	}
	ready := false
	stage := "socket"
	defer func() {
		if err != nil && !ready {
			analytics.SpoolStartup(dir, server.Version, stage, err)
		}
	}()
	// A root daemon keeps its socket where only root can write; a daemon running as the
	// user keeps it in the user's directory. A running daemon of either kind is in the way.
	userSock := paths.SocketPathIn(dir)
	sock := userSock
	if id.Privileged {
		sock = paths.PrivilegedSocketPath(id.UID)
	}
	log.Printf("socket %s (uid %d, privileged=%v)", sock, id.UID, id.Privileged)

	// A daemon outlives the terminal that started it (sudo -b leaves it in that session),
	// so closing the terminal must not end it.
	signal.Ignore(syscall.SIGHUP)
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	for _, running := range uniqueStrings(userSock, paths.PrivilegedSocketPath(id.UID)) {
		if transport.Alive(running) {
			if err := takeOver(ctx, running, id); err != nil {
				return false, false, err
			}
		}
	}
	lis, err := transport.Listen(sock, transport.Peer{UID: id.UID, GID: id.GID, SID: id.SID})
	if err != nil {
		return false, false, err
	}

	stage = "assets"
	assets, err := prepareAssets(assetDir(), dir, id.Privileged)
	if err != nil {
		lis.Close()
		return false, false, fmt.Errorf("prepare bundled geo data: %w", err)
	}
	if id.Privileged { // only a privileged daemon can bring TUN up; Windows needs Wintun for it
		if err := wintun.Ensure(assetDir()); err != nil {
			log.Printf("write wintun.dll beside the executable: %v", err)
		}
	}
	// Something may be keeping traffic in while this daemon replaces another one. That one
	// then left the system's DNS as it was, for this one to take over.
	held := id.Privileged && hold.Active()
	xc := xray.New(assets)
	defer xc.Close() // tears down the TUN and the proxy on every exit path
	// Masir's DNS is IPv4-only. Make the patched TUN refuse IPv6 TCP with RST
	// (and drop other IPv6) so Happy Eyeballs falls back to IPv4 immediately
	// instead of stalling on a proxy with no IPv6 egress. Tailscale's more
	// specific IPv6 routes bypass the TUN and are unaffected.
	_ = os.Setenv("MASIR_TUN_BLOCK_IPV6", "1")
	if id.Privileged {
		stage = "system_dns"
		if err := xc.EnableSystemDNS(held, hold.Active); err != nil {
			lis.Close()
			return false, false, fmt.Errorf("recover system DNS: %w", err)
		}
	}
	if held {
		recoverDNS := func() {
			if err := xc.RecoverSystemDNS(); err != nil {
				log.Printf("recover system DNS: %v", err)
			}
		}
		defer func() {
			if err != nil && !hold.Active() {
				recoverDNS() // this start failed, and the next one may not come
			} // else the end of the hold does it, and names must not leak until then
		}()
		go func() {
			hold.Wait(ctx)
			if ctx.Err() != nil {
				return
			}
			recoverDNS() // in case the tunnel didn't come up
			if err := xc.CheckHeldRoute(ctx); err != nil {
				log.Printf("system DNS: names may not resolve: %v; another VPN may use that address", err)
			}
		}()
	}
	daemon := server.New(xc, id)
	if idle {
		daemon.StartIdle()
	}
	if id.Privileged {
		daemon.HoldTrafficWith(func() { holdTraffic(self, id) })
	}
	defer daemon.CloseAnalytics()
	defer func() {
		if r := recover(); r != nil {
			daemon.TrackPanic(r, debug.Stack())
			panic(r)
		}
	}()
	guard := newPanicGuard(daemon)
	daemon.PanicsTo(guard.background)
	stage = "boot"
	if err := daemon.Boot(ctx, dir); err != nil {
		lis.Close()
		return false, false, err
	}
	ready = true

	log.Printf("serving %s (uid %d, root: %v) on %s", id.Name, id.UID, id.Privileged, sock)
	return serve(ctx, daemon, guard, newGRPCServer(daemon, guard), lis)
}

func newGRPCServer(daemon *server.Server, guard *panicGuard) *grpc.Server {
	// Editing sends a server's whole JSON back, which a provider may have padded past
	// gRPC's 4 MiB default. The socket is only the served user's.
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(guard.unary, daemon.UnaryInterceptor()),
		grpc.StreamInterceptor(guard.stream), grpc.MaxRecvMsgSize(16<<20))
	pb.RegisterDaemonServiceServer(srv, daemon)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	return srv
}

// serve answers calls on lis until ctx is done, a client stops the daemon, or a handler
// panics. It returns what run does.
func serve(ctx context.Context, daemon *server.Server, guard *panicGuard, srv *grpc.Server, lis net.Listener) (restart, stillIdle bool, err error) {
	// Serve on a goroutine so a stop is bounded: a call that never returns must not keep
	// the daemon alive, nor the service manager waiting for it.
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()
	stopping := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-daemon.Stopped():
		}
		close(stopping)
	}()

	var serveErr error
	select {
	case serveErr = <-served:
	case err := <-guard.failed:
		// Everything from here on is on the guard's clock: it may need a lock the handler
		// still holds.
		log.Println("shutting down after a panic")
		daemon.BeginShutdown()
		gracefulStop(srv, shutdownGrace)
		return false, false, err
	case <-stopping:
		// A supervisor's signal (launchd's bootout, systemd's stop) reaches us here and
		// nobody is waiting for a reply; a client's Shutdown already closed stopped, and
		// BeginShutdown is safe twice. Either way the streams must end, or GracefulStop
		// would wait on the app's open status and traffic streams until the supervisor
		// killed the process — which is what made an install look stuck.
		daemon.BeginShutdown()
		log.Println("shutting down")
		if ctx.Err() == nil && !daemon.RestartRequested() {
			// A client asked, not the supervisor, which must hear of it before the exit.
			stayStopped(ctx)
		}
		if gracefulStop(srv, shutdownGrace) {
			serveErr = <-served
		} else {
			log.Printf("a call was still running after %s; exiting anyway", shutdownGrace)
		}
	}
	if serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
		daemon.TrackDaemonError("serve", serveErr)
		daemon.TrackDaemonStopped("error")
		return false, false, serveErr
	}
	reason := "signal"
	if daemon.RestartRequested() {
		reason = "update"
	}
	daemon.TrackDaemonStopped(reason)
	return daemon.RestartRequested(), daemon.Idle(), nil
}

// stopSelf is service.StopSelf, replaceable in tests.
var stopSelf = service.StopSelf

// stopSelfTimeout bounds the wait for the service manager's signal.
var stopSelfTimeout = 10 * time.Second

// stayStopped has the service manager stop this daemon when it would start it again after
// a clean exit, as OpenRC's supervise-daemon does. Without it `masir daemon stop` would be
// a restart. It returns once the manager's signal has come.
func stayStopped(ctx context.Context) {
	if !stopSelf() {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(stopSelfTimeout):
		log.Print("the service manager didn't stop masir; exiting, so it may start it again")
	}
}

// shutdownGrace bounds the graceful part of a stop. Every stream ends when the daemon is
// asked to shut down, so this is only a backstop for a call that ignores it (a latency
// test still running, say). Past it the daemon returns anyway and the process exits,
// rather than leaving the service manager to wait and then kill it.
const shutdownGrace = 5 * time.Second

// gracefulStop waits for in-flight calls and reports whether they all finished.
func gracefulStop(srv *grpc.Server, grace time.Duration) bool {
	done := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(grace):
		return false
	}
}

// configDir is the served user's masir directory. As root it's derived from their home
// (and handed to them); otherwise it's the same ConfigDir the CLI uses.
func configDir(id identity.Identity) (string, error) {
	if !id.Privileged {
		return paths.ConfigDir()
	}
	// Root works inside a directory its user controls: pin it, so nothing the user
	// swaps in (a symlink, say) can steer the daemon's file operations elsewhere.
	dir := paths.ConfigDirOf(id.Home)
	return dir, userfs.Pin(dir, id.UID, id.GID)
}

// assetDir holds geoip.dat/geosite.dat next to the binary; a service's working
// directory is "/", so "." would find nothing.
func assetDir() string {
	exe, err := paths.Executable()
	if err != nil {
		return "."
	}
	// The macOS service wrapper starts a symlink to the real binary, and the geo data
	// sits beside the real binary, not inside the wrapper.
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe)
}

func prepareAssets(source, config string, privileged bool) (string, error) {
	if !geopack.Packed(source) {
		return source, nil // CLI archives and installed services keep their raw pair
	}
	base, err := geoCacheDir(config, privileged)
	if err != nil {
		return "", err
	}
	return geopack.Cached(source, base)
}

// takeOver asks a running daemon to step aside. Only a root daemon takes over: that's
// the hand-over after the user grants root for TUN. A second background daemon refuses.
//
// A supervised daemon is the exception's exception: when a service is installed only the
// service itself may replace the daemon on the socket, because a service daemon that a
// client stopped is not started again (Restart=on-failure, KeepAlive{SuccessfulExit:false},
// or stayStopped under OpenRC).
// A stray `masir daemon run` would otherwise end the service for good.
func takeOver(ctx context.Context, sock string, id identity.Identity) error {
	if !id.Privileged {
		return errors.New("masird is already running")
	}
	if !mayTakeOver(service.Installed(), service.Supervised()) {
		return errors.New("the masir service owns this socket; restart the service instead of starting a second daemon")
	}
	conn, err := grpc.NewClient("passthrough:///masird",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return transport.DialContext(ctx, sock)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()

	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := pb.NewDaemonServiceClient(conn).Shutdown(callCtx, &pb.ShutdownRequest{}); err != nil {
		return fmt.Errorf("ask the running daemon to stop: %w", err)
	}
	log.Println("asked the daemon on " + sock + " to stop; taking over")
	deadline := time.Now().Add(10 * time.Second)
	for transport.Alive(sock) {
		if time.Now().After(deadline) {
			return errors.New("the running daemon didn't stop within 10s")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// mayTakeOver reports whether this daemon may stop the one holding the socket. Without a
// service, any privileged daemon may: that is the hand-over from the user's daemon to a
// root one. With a service installed, only the service itself may replace its daemon.
func mayTakeOver(serviceInstalled, supervised bool) bool {
	return !serviceInstalled || supervised
}

// uniqueStrings drops repeats (Windows has one pipe for every kind of daemon).
func uniqueStrings(in ...string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
