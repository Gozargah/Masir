package server

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/hold"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// retryEvery is how often a config that failed to apply in the background is retried.
const retryEvery = 15 * time.Second

// maxRetryTicks is the longest pause between those retries, in ticks of retryEvery, while
// an earlier config runs.
const maxRetryTicks = int(10 * time.Minute / retryEvery)

type Server struct {
	diagnosticPath string
	pb.UnimplementedDaemonServiceServer
	xray      *xray.Core
	id        identity.Identity
	startedAt time.Time

	// mu serializes every change to state, the selection and the running config.
	mu                sync.Mutex
	xrayMu            sync.Mutex // serializes the shutdown check/start with the final Close
	dir               string
	state             store.State
	routingGeneration uint64
	resolved          []compose.ResolvedRule // user rules as last applied
	running           running                // what the last successful apply brought up
	lastErr           string                 // why what runs doesn't match the state, from a background apply
	retryPause        int                    // ticks of retryEvery between retries, 0 before the first
	retryIn           int                    // ticks left until the next one
	retryMet          []string               // the failures those retries have met since they started over
	config            []byte                 // the composed Xray config, as written to xray.json
	// ruleProblems are the enabled rules the geo data can't build, as of the last check
	// (see gate); suspended is the subset the running config leaves out.
	ruleProblems []rulecheck.Problem
	suspended    map[string]bool

	testMu    sync.Mutex
	tests     map[string]context.CancelFunc // named test ID -> its cancel function
	probes    map[uint64]context.CancelFunc // every latency probe, named or not
	nextProbe uint64

	analytics    *analytics.Client
	lastEvent    atomic.Pointer[eventState] // for an event while mu is taken
	connectivity connectivityMetrics

	logs    *hub
	changes *signal
	subs    *subs.Manager // set by Boot
	draft   *subs.Draft   // what subs will hold, while a setup is applied. Guarded by mu.

	upd          *updates    // set by Boot
	updProxyRest update.Rest // a proxy that just failed an update's request
	updProxy     string      // the selection it failed with; see updateProxyChangedLocked
	restart      atomic.Bool // the daemon stopped to start a newly installed version
	stopTracked  sync.Once   // daemon_stopped is recorded once
	subCount     atomic.Int64
	totalConfigs atomic.Int64
	// heldPorts is true from Boot until the first apply finishes or BeginShutdown closes
	// Xray. It is what makes a port that is still taken during boot the daemon this one
	// replaced, on its way out (a service being removed, a root daemon taking over),
	// instead of a failure to report. It ends at the first apply so a later start (after
	// Power went off) reports a busy port at once.
	heldPorts atomic.Bool
	// shuttingDown is set when BeginShutdown begins. An apply that is waiting for a port
	// (or building a config) must not bring Xray back up after shutdown closed it.
	shuttingDown atomic.Bool
	// down is set once shutdown closed Xray. Calls are still answered for a while, and
	// whoever keeps traffic in meanwhile must not take the tunnel for running.
	down atomic.Bool
	// idle keeps Xray down, power and always-on proxy alike, until a client turns
	// masir on: a daemon the CLI started for other work (subscriptions, rules,
	// updates) shouldn't start proxying.
	idle atomic.Bool

	// trial is the tunnel nobody has confirmed yet; nil when what runs is what is saved.
	// Guarded by mu. trialFromIdle says the daemon was idle before it, for Idle.
	trial         *tunTrial
	trialFromIdle atomic.Bool

	// prepareTimer builds the next start's Xray a moment after masir turns off. It is nil
	// until Boot. Guarded by mu.
	prepareTimer *time.Timer

	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
	shutdownOnce   sync.Once
	shutdownDone   chan struct{}

	// activeCommits tracks a desktop install that has entered its commit phase.
	// Shutdown refuses new commits and waits for active ones instead of exiting
	// in the middle of replacing the service.
	commitMu      sync.Mutex
	activeCommits int
	commitIdle    chan struct{}

	stopOnce sync.Once
	stopped  chan struct{}

	holdTraffic func() // see HoldTrafficWith; nil when there is no tunnel to hold it for
	// onPanic is what PanicsTo set.
	onPanic func(ctx context.Context, where string, value any)

	geoMu    sync.RWMutex
	geoCache map[string]geoCacheEntry

	collectMu          sync.Mutex // ordered after mu; serializes collection and attribution
	trafficMu          sync.Mutex
	lastXrayGen        uint64
	cumulativeOutbound map[string]xray.Traffic
	cumulativeServer   map[string]xray.Traffic // key: "subID/configID"
	lastXrayOutbound   map[string]xray.Traffic
	outboundServer     map[string]string // the server a pinned outbound counts for, as in cumulativeServer
}

type running struct {
	proxy     bool
	proxyAddr string
	tun       bool
	tunName   string // kept while the TUN runs: Xray can't rename one
}

func New(xc *xray.Core, id identity.Identity) *Server {
	if xc == nil {
		panic("server.New: xray core is nil")
	}
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	s := &Server{
		xray:               xc,
		id:                 id,
		startedAt:          time.Now(),
		state:              store.State{Settings: store.DefaultSettings()},
		logs:               newHub(),
		changes:            newSignal(),
		tests:              map[string]context.CancelFunc{},
		probes:             map[uint64]context.CancelFunc{},
		shutdownCtx:        shutdownCtx,
		shutdownCancel:     shutdownCancel,
		shutdownDone:       make(chan struct{}),
		stopped:            make(chan struct{}),
		geoCache:           map[string]geoCacheEntry{},
		cumulativeOutbound: map[string]xray.Traffic{},
		cumulativeServer:   map[string]xray.Traffic{},
		lastXrayOutbound:   map[string]xray.Traffic{},
		outboundServer:     map[string]string{},
	}
	xray.SetLogSink(s.Log)
	return s
}

// Boot loads state from dir, brings Xray to what the settings ask for, and until ctx is
// done keeps subscriptions fresh and retries a config that failed to start. It fails
// only if state can't be loaded, so a UI can still connect and fix a broken config.
func (s *Server) Boot(ctx context.Context, dir string) error {
	// A setup that was being saved when the last daemon died is undone before anything reads
	// a part of it.
	if err := userfs.RecoverTogether(filepath.Join(dir, setupJournal)); err != nil {
		return fmt.Errorf("undo a setup that wasn't saved whole: %w", err)
	}
	userfs.RemoveLeftovers(dir, func(target string) bool {
		return target == setupJournal || target == renderedConfig || store.IsFile(target)
	})
	st, err := store.Load(dir)
	if err != nil {
		return err
	}
	m, err := subs.NewManager(filepath.Join(dir, "subscriptions"), filepath.Join(dir, "active.json"), s.xray.Dial)
	if err != nil {
		return err
	}
	m.Log = s.Log
	m.OnChange = s.subscriptionsChanged
	m.OnRefresh = s.subscriptionsRefreshed
	m.OnPanic = s.onPanic
	m.ProbeDNS = s.probeDNS
	m.BuildProbeProfile = func(c subs.Config) ([]byte, error) {
		state := store.State{Settings: store.DefaultSettings()}
		state.Settings.Fallback = store.FallbackProxy
		out, err := compose.Build(compose.Input{State: state, ActiveProfile: c.Profile})
		if err != nil {
			return nil, err
		}
		if err := xray.CheckNoLocalFiles(out.Config); err != nil {
			return nil, err
		}
		return out.Config, nil
	}
	m.SetInterval(time.Duration(st.Settings.SubIntervalMinutes) * time.Minute)
	m.KeepOrder() // after Log is set: a failure belongs in the log
	s.subs = m
	s.refreshSubscriptionCounts()

	// An idle daemon is one a short command started for its own work. It leaves Xray
	// down, but it must not change what the person chose: the saved power and tunnel
	// state come back when a daemon that isn't idle starts. status() reports power as
	// off while idle, so a UI doesn't show "Connecting..." for a daemon that may never
	// start Xray.
	s.initUpdates(dir)
	s.mu.Lock()
	s.dir, s.state = dir, st
	s.initDiagnostics()
	m.Diagnostic = s.diagnostic
	s.heldPorts.Store(true)
	s.prepareTimer = time.AfterFunc(prepareDelay, s.prepareStart)
	s.prepareTimer.Stop()
	s.analytics = analytics.New(analytics.Options{
		Dir:     dir,
		Version: Version,
		Enabled: st.Settings.Analytics,
		Proxy:   xray.Selected{Core: s.xray},
	})
	// Finish or roll back an interrupted geo update before Xray reads the files.
	// Recovery failure is recorded but must not keep the daemon from booting.
	if err := update.RecoverGeo(s.xray.AssetDir()); err != nil {
		s.diagnostic(ctx, "warn", "Recover geo data", err)
	}
	trial, lasts := s.tryAtBootLocked()
	if err := s.reconcileLocked(ctx); err != nil {
		log.Printf("start xray: %v", err)
	}
	if trial != nil {
		s.startTrialClock(trial, lasts)
		s.Log("info", fmt.Sprintf("the saved tunnel is on trial for %s: a command started this daemon and waits for it to be confirmed", lasts))
	}
	// Boot is the handover, and it ends with this first apply: whatever the daemon this
	// one replaced was holding, it has either let go or the apply above reported it. A
	// later start (Power off, then on again) must report a busy port at once instead of
	// waiting out the patience again for a predecessor that is long gone.
	s.heldPorts.Store(false)
	s.mu.Unlock()
	s.track("daemon_started", map[string]any{
		"idle":       s.idle.Load(),
		"privileged": s.id.Privileged,
	})

	s.analytics.VerifyUpdateRestart(Version)

	go m.Run(ctx)
	go s.retryFailed(ctx)
	go s.maintainUpdates(ctx)
	go s.analyticsLoop(ctx)
	return nil
}

// StartIdle makes Boot leave Xray down and masir off, until SetPower turns it on or
// always-on proxy is switched on. Call it before Boot.
func (s *Server) StartIdle() { s.idle.Store(true) }

// Idle reports whether the daemon is still idle. A tunnel on trial doesn't count: a restart
// goes back to what was there before it.
func (s *Server) Idle() bool { return s.idle.Load() || s.trialFromIdle.Load() }

// Stopped is closed when a client asks the daemon to shut down.
func (s *Server) Stopped() <-chan struct{} { return s.stopped }

// Restart ends the daemon so it starts the binary on disk in its place, as after a
// deferred update.
func (s *Server) Restart(_ context.Context, _ *pb.RestartRequest) (*pb.RestartResponse, error) {
	s.Log("info", "restart requested")
	s.restartForUpdate()
	return &pb.RestartResponse{}, nil
}

func (s *Server) Shutdown(ctx context.Context, _ *pb.ShutdownRequest) (*pb.ShutdownResponse, error) {
	s.Log("info", "shutdown requested")
	s.TrackDaemonStopped("client")
	s.BeginShutdown()
	return &pb.ShutdownResponse{}, nil
}

// trafficHeld is a variable for tests.
var trafficHeld = hold.Active

// HoldTrafficWith sets what keeps traffic from leaving around the tunnel while the daemon
// restarts into a new version. It is called right before the tunnel goes down, and returns
// once it is safe to do that. Call it before Boot.
func (s *Server) HoldTrafficWith(f func()) { s.holdTraffic = f }

// PanicsTo sets what ends the daemon after a panic in work on subscriptions that no handler
// waits for. It is called while recovering. Call it before Boot.
func (s *Server) PanicsTo(f func(ctx context.Context, where string, value any)) { s.onPanic = f }

// BeginShutdown tears down what the daemon serves and tells its clients to go: every
// stream ends, so a graceful stop can finish. Shutdown uses it after saying why; a
// supervisor's signal (launchd's bootout, systemd's stop) uses it directly, because
// nobody is waiting for a reply there and an open stream would hold the process — and
// the service manager waiting for it — until it's killed. It is safe to call twice.
func (s *Server) BeginShutdown() {
	s.shutdownOnce.Do(func() {
		if s.shutdownDone == nil {
			s.shutdownDone = make(chan struct{})
		}
		defer close(s.shutdownDone)
		s.beginShutdown()
	})
	if s.shutdownDone != nil {
		<-s.shutdownDone
	}
}

func (s *Server) beginShutdown() {
	// Set before anything that can wait on s.mu: an apply holding mu may be waiting for a
	// port or building a config, and it must not start Xray once this closes it. An apply
	// that already passed the check holds xrayMu, so the final Close waits for it.
	s.shuttingDown.Store(true)
	// Long calls derive from the shared shutdown context so they observe shutdown
	// even without a TestId or a stream select. A desktop install already past its
	// commit gate is waited for rather than cancelled mid-replace.
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	s.cancelLatencyTests()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.collectTraffic(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	// Tear the TUN and proxy down before answering. A new daemon waits for the reply
	// before taking the socket, so returning first would let it start while the old TUN
	// still held its address.
	if s.restart.Load() && s.holdTraffic != nil {
		s.holdTraffic()
	}
	s.xrayMu.Lock()
	s.heldPorts.Store(false)
	held := trafficHeld()
	if held {
		_ = s.xray.CloseHeld()
	} else {
		_ = s.xray.Close()
	}
	s.down.Store(true)
	if held && !trafficHeld() {
		// The hold ended meanwhile, and may still have taken the tunnel for running. This
		// comes after down, so at least one of the two restores the DNS.
		if err := s.xray.RecoverSystemDNS(); err != nil {
			log.Printf("recover system DNS: %v", err)
		}
	}
	s.xrayMu.Unlock()
	s.xray.Settle()
	// Service/geo replacement must finish (or roll back in-process) before the
	// process exits; uploads and authentication were cancelled above.
	s.waitCommits()
	s.stopOnce.Do(func() { close(s.stopped) })
}

// stoppingContext derives a context canceled when ctx is canceled or the daemon
// begins shutting down / stops. Long calls use it so a graceful stop doesn't wait
// for them.
func (s *Server) stoppingContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	var stops []func() bool
	if s.shutdownCtx != nil {
		if s.shutdownCtx.Err() != nil {
			cancel()
			return ctx, cancel
		}
		stops = append(stops, context.AfterFunc(s.shutdownCtx, cancel))
	}
	if s.stopped != nil {
		select {
		case <-s.stopped:
			cancel()
			for _, stop := range stops {
				stop()
			}
			return ctx, cancel
		default:
			go func() {
				select {
				case <-s.stopped:
					cancel()
				case <-ctx.Done():
				}
			}()
		}
	}
	return ctx, func() {
		for _, stop := range stops {
			stop()
		}
		cancel()
	}
}

// beginCommit registers a desktop commit, refusing it if shutdown has begun.
func (s *Server) beginCommit() bool {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if s.shuttingDown.Load() {
		return false
	}
	if s.stopped != nil {
		select {
		case <-s.stopped:
			return false
		default:
		}
	}
	if s.activeCommits == 0 {
		s.commitIdle = make(chan struct{})
	}
	s.activeCommits++
	return true
}

func (s *Server) endCommit() {
	s.commitMu.Lock()
	if s.activeCommits > 0 {
		s.activeCommits--
	}
	if s.activeCommits == 0 && s.commitIdle != nil {
		close(s.commitIdle)
	}
	s.commitMu.Unlock()
}

func (s *Server) waitCommits() {
	for {
		s.commitMu.Lock()
		if s.activeCommits == 0 {
			s.commitMu.Unlock()
			return
		}
		ch := s.commitIdle
		s.commitMu.Unlock()
		<-ch
	}
}

func (s *Server) retryFailed(ctx context.Context) {
	t := time.NewTicker(retryEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.mu.Lock()
		s.retryLocked(ctx)
		s.mu.Unlock()
	}
}

// retryLocked is one tick of retryFailed. It reports whether it applied the state again.
//
// A config that can't start stops the one that runs before that one is brought back, so
// each retry drops every connection. While one runs, the retries of the same failure get
// rarer. With nothing running there is nothing to interrupt, and a boot recovers as soon as
// it can.
// Expects s.mu held.
func (s *Server) retryLocked(ctx context.Context) bool {
	if s.lastErr == "" {
		return false
	}
	if s.retryIn > 1 && s.xray.Running() {
		s.retryIn--
		return false
	}
	pause, before := min(max(2*s.retryPause, 2), maxRetryTicks), s.lastErr
	err := s.reconcileLocked(ctx)
	switch {
	case err == nil || !s.xray.Running():
		s.resetRetryLocked()
	case s.lastErr == before || slices.Contains(s.retryMet, s.lastErr) || len(s.retryMet) >= maxRetryMet:
		s.retryPause, s.retryIn = pause, pause
	default:
		// A new failure is as young as any other. One that comes back is not new: of two
		// ports that are taken, Xray names the one it happened to try first.
		if len(s.retryMet) == 0 {
			s.retryMet = append(s.retryMet, before)
		}
		s.retryMet = append(s.retryMet, s.lastErr)
		s.retryPause, s.retryIn = 0, 0
	}
	return true
}

// maxRetryMet is how many different failures the retries tell apart. After that the
// retries get rarer whatever the failure says.
const maxRetryMet = 4

// resetRetryLocked makes the next failure's first retry come after retryEvery again.
func (s *Server) resetRetryLocked() { s.retryPause, s.retryIn, s.retryMet = 0, 0, nil }

var Version = "dev" // overridden via -ldflags "-X .../server.Version=0.1.0"

func (s *Server) GetXrayVersion(ctx context.Context, req *pb.GetXrayVersionRequest) (*pb.GetXrayVersionResponse, error) {
	return &pb.GetXrayVersionResponse{
		Version: s.xray.GetVersion(),
	}, nil
}

func (s *Server) GetXrayConfig(ctx context.Context, _ *pb.GetXrayConfigRequest) (*pb.GetXrayConfigResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &pb.GetXrayConfigResponse{Json: string(s.config)}, nil
}
