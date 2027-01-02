package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/order"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	"github.com/Gozargah/Masir/libs/masir-daemon/ports"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// changeHooks lets a caller participate in the serialized state transition without
// releasing s.mu between validation, apply, save and its own side effects.
type changeHooks struct {
	begin  func()            // under s.mu before the change is validated
	abort  func()            // under s.mu when the change did not commit
	commit func(store.State) // under s.mu once the new state is saved and installed
	// save replaces how the new state is saved, for a change that is more than the state.
	// It saves all of it or nothing. What it gets is without a trial (see tunTrial.saved).
	save func(prev, next store.State) error
}

// saveDiff saves what differs between prev and next. A setup that could neither be saved
// whole nor undone comes first: its journal would put older files over these at the next start.
func (s *Server) saveDiff(prev, next store.State) error {
	if err := userfs.RecoverTogether(filepath.Join(s.dir, setupJournal)); err != nil {
		return err
	}
	return store.SaveDiff(s.dir, prev, next)
}

// change edits a copy of the state, applies it, and saves it only once it runs.
func (s *Server) change(ctx context.Context, msg string, fn func(*store.State) error) error {
	return s.changeWith(ctx, msg, fn, changeHooks{})
}

// lockForChange takes s.mu for a change that ctx's caller asked for. It refuses one whose
// caller left while it waited: they gave up, may have done something else since, and would
// not expect the old request to take effect now. Past this, and the same question before
// Xray is touched (applyXray, Core.Apply), a change is finished and saved whoever still waits.
// On an error s.mu isn't held.
func (s *Server) lockForChange(ctx context.Context) error {
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return toStatus(err)
	}
	return nil
}

func (s *Server) changeWith(ctx context.Context, msg string, fn func(*store.State) error, hooks changeHooks) error {
	if err := s.lockForChange(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()

	saved := s.trial.saved(s.state)
	if hooks.begin != nil {
		hooks.begin()
	}
	committed := false
	aborted := false
	// abort reverses the begin hook once. A failed save calls it before rolling the
	// runtime back, and the deferred cleanup must not undo it a second time.
	abort := func() {
		if !aborted {
			aborted = true
			if hooks.abort != nil {
				hooks.abort()
			}
		}
	}
	defer func() {
		if !committed {
			abort()
		}
	}()

	next := s.state.Clone()
	if err := fn(&next); err != nil {
		return toStatus(err)
	}
	if err := s.applyLocked(ctx, next, true); err != nil {
		return err
	}
	save := hooks.save
	if save == nil {
		save = s.saveDiff
	}
	if err := save(saved, s.trial.saved(next)); err != nil {
		// Restore pre-transaction settings such as idle before rolling the runtime
		// back. Otherwise rollback applies the old state with idle still cleared and
		// can leave Xray running while the abort hook marks the daemon idle again.
		abort()
		if restoreErr := s.applyLocked(context.WithoutCancel(ctx), s.state, false); restoreErr != nil {
			// The runtime still differs from the saved state. Report it and wake the
			// retry loop so it reconciles back to the saved state instead of carrying
			// an unreported divergence until restart.
			s.recordApplyFailureLocked(ctx, "Restore previous configuration", restoreErr)
		}
		return status.Error(codes.Internal, "save state: "+err.Error())
	}
	steps.Mark(ctx, "save")
	s.state = next
	if hooks.commit != nil {
		hooks.commit(next)
	}
	committed = true
	if msg != "" {
		s.Log("info", msg)
	}
	return nil
}

// recordApplyFailureLocked records a divergence between what runs and the saved state
// so status reports it and the background retry loop reconciles it.
func (s *Server) recordApplyFailureLocked(ctx context.Context, action string, err error) {
	if err == nil {
		return
	}
	s.lastErr = status.Convert(err).Message()
	s.resetRetryLocked()
	s.diagnostic(ctx, "error", action, err)
	s.changes.notify()
}

// xrayApplyUnexpected classifies expected transport/port/TUN failures apart from
// unexpected core errors for telemetry. Expected failures remain operational events
// without a scrubbed error message or an exception.
func xrayApplyUnexpected(err error) bool {
	return !expectedApplyError(err)
}

// applyLocked composes st with the current selection and brings Xray to it:
// running when power or always-on proxy is on (and the daemon isn't idle), stopped
// otherwise. Expects s.mu held.
//
// attended says a caller is waiting on the result and can be asked what to do about rules
// that can't be built (see gate); background applies pass false.
func (s *Server) applyLocked(ctx context.Context, st store.State, attended bool) error {
	return s.applyLockedWithCollection(ctx, st, attended, true)
}

// Selection changes collect before switching the active config.
func (s *Server) applyLockedWithCollection(ctx context.Context, st store.State, attended, collect bool) error {
	active, err := s.activeServer()
	if err != nil {
		return status.Error(codes.Internal, "read selection: "+err.Error())
	}
	runs := st.Settings.XrayRuns() && !s.idle.Load()
	tun := runs && st.Settings.Power && st.Settings.Tun && s.id.Privileged
	skip, err := s.gate(st, len(active.Outbound) > 0 || active.Profile != nil, runs, attended)
	if err != nil {
		return err
	}
	steps.Mark(ctx, "rules")
	tunName := ""
	if tun {
		tunName = s.tunName()
	}
	p, out, err := s.composeLocked(st, active, skip, runs, tunName, tun)
	if err != nil {
		return err
	}
	steps.Mark(ctx, "config")

	if collect {
		s.collectTrafficLocked(ctx)
	}

	wasRunning := s.xray.Running()
	if runs && !wasRunning {
		// Xray reports a taken port only after its API feature has started, and a Close
		// right then races xray-core's commander. Checking ports first turns that crash
		// into the error the person would have seen.
		if err := s.handoverPatience(ctx, st, probePorts(st)); err != nil {
			mode := "proxy"
			if tun {
				mode = "tun"
			}
			s.trackErrorLocked(st, "xray_apply_failed", err, operationProps(ctx, map[string]any{"mode": mode}), xrayApplyUnexpected(err))
			return status.Error(codes.Internal, err.Error())
		}
		steps.Mark(ctx, "ports")
	}
	if runs {
		if err := s.applyXray(ctx, p); err != nil {
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return toStatus(err) // the caller left before Xray was touched; nothing failed
			}
			mode := "proxy"
			if tun {
				mode = "tun"
			}
			s.trackErrorLocked(st, "xray_apply_failed", err, operationProps(ctx, map[string]any{"mode": mode}), xrayApplyUnexpected(err))
			return status.Error(codes.Internal, err.Error())
		}
	} else if err := s.xray.Close(); err != nil {
		s.trackErrorLocked(st, "xray_apply_failed", err, operationProps(ctx, map[string]any{"mode": "off"}), xrayApplyUnexpected(err))
		return status.Error(codes.Internal, err.Error())
	}
	steps.Mark(ctx, "stop") // what Apply timed itself is already counted
	s.routingGeneration++
	s.resolved = out.Rules
	s.running = running{proxy: runs, tun: tun, tunName: tunName}
	s.updateProxyChangedLocked(active, runs && !wasRunning)
	if !wasRunning && runs {
		mode := "proxy"
		if tun {
			mode = "tun"
		}
		s.trackLocked(st, "xray_started", map[string]any{"mode": mode})
		// The log stream carries this with a timestamp, which is what `masir
		// doctor` counts to spot a core that keeps restarting.
		s.Log("info", "xray started ("+mode+")")
	} else if wasRunning && !runs {
		s.trackLocked(st, "xray_stopped", map[string]any{"reason": "state"})
	}
	if runs {
		host := "127.0.0.1"
		if st.Settings.AllowLAN {
			host = "0.0.0.0"
		}
		s.running.proxyAddr = net.JoinHostPort(host, strconv.Itoa(st.Settings.ProxyPort))
	}
	defer s.changes.notify()
	s.prepareSoon(runs)

	// xray.json is output: what runs (or would), for people to read. Never read back.
	if raw, err := p.Marshal(); err == nil {
		s.config = raw
		if err := userfs.WriteOutput(filepath.Join(s.dir, renderedConfig), raw); err != nil {
			s.Log("warn", "write xray.json: "+err.Error())
		}
	}
	// What runs now matches what is saved, so an error from an earlier background
	// apply no longer describes this daemon.
	s.lastErr = ""
	s.resetRetryLocked()
	return nil
}

// composeLocked builds the profile st runs as. Expects s.mu held.
func (s *Server) composeLocked(st store.State, active subs.Active, skip map[string]bool, runs bool, tunName string, tun bool) (*xray.Profile, compose.Output, error) {
	logDir := s.logDir()
	out, err := compose.Build(compose.Input{
		Skip:                 skip,
		State:                st,
		Proxy:                runs,
		Tun:                  tun,
		TunName:              tunName,
		NoIPv6:               compose.NoIPv6(),
		LogDir:               logDir,
		Active:               active.Outbound,
		ActiveProfile:        active.Profile,
		ActiveID:             active.ConfigID,
		ActiveSubscriptionID: active.SubscriptionID,
		Resolve:              s.resolveTarget,
	})
	if err != nil {
		return nil, out, status.Error(codes.Internal, "compose: "+err.Error())
	}
	managedLog := ""
	if logDir != "" {
		managedLog = filepath.Join(logDir, "xray-error.log")
	}
	if s.id.Privileged {
		// Root runs configs it didn't write (a subscription's servers, custom inbounds):
		// none may point Xray at a file.
		if err := xray.CheckNoLocalFiles(out.Config, managedLog); err != nil {
			return nil, out, status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	p, err := xray.ParseProfile(out.Config, managedLog)
	if err != nil {
		return nil, out, status.Error(codes.Internal, "compose: "+err.Error())
	}
	if runs { // turning masir off must work whatever is selected
		if err := s.xray.CheckOutbounds(p); err != nil {
			return nil, out, status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return p, out, nil
}

// prepareDelay lets a run of changes made while masir is off end before the next start is
// prepared for the last of them.
const prepareDelay = 250 * time.Millisecond

// prepareSoon plans prepareStart after an apply, or drops the plan when Xray runs. An
// idle daemon only does other work, and may never start Xray. Expects s.mu held.
func (s *Server) prepareSoon(runs bool) {
	if s.prepareTimer == nil {
		return
	}
	if runs || s.idle.Load() || s.shuttingDown.Load() {
		s.prepareTimer.Stop()
		return
	}
	s.prepareTimer.Reset(prepareDelay)
}

// prepareStart builds the Xray that turning masir on would start, so that doesn't wait
// for it. An error is left for the start itself, which has somebody to tell.
func (s *Server) prepareStart() {
	p := s.nextStart()
	if p == nil {
		return
	}
	// Excludes a geo update, which can't replace files Windows has open.
	s.xrayMu.Lock()
	defer s.xrayMu.Unlock()
	if s.shuttingDown.Load() {
		return
	}
	_ = s.xray.Prepare(p)
}

// nextStart is the profile for the saved state with masir on, or nil when Xray runs
// already or its start would be refused.
func (s *Server) nextStart() *xray.Profile {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle.Load() || s.xray.Running() || len(s.ruleProblems) > 0 {
		return nil
	}
	active, err := s.subs.Active()
	if err != nil {
		return nil
	}
	st := s.state.Clone()
	st.Settings.Power = true
	tun, tunName := st.Settings.Tun && s.id.Privileged, ""
	if tun {
		tunName = s.tunName()
	}
	p, _, err := s.composeLocked(st, active, nil, true, tunName, tun)
	if err != nil {
		return nil
	}
	return p
}

// tunName keeps the interface going while it runs. Xray can't rename a TUN through its
// API, so picking a new number would mean tearing the interface and its routes down and
// back up on every apply, dropping every connection that goes through it.
func (s *Server) tunName() string {
	if s.running.tun && s.running.tunName != "" {
		return s.running.tunName
	}
	return compose.TunName()
}

// reconcileLocked applies the saved state when no caller is waiting on the result (boot,
// subscription refreshes, retries). A failure is kept in lastErr for the status and the
// retry loop, since nothing else would report it. Expects s.mu held.
func (s *Server) reconcileLocked(ctx context.Context) error {
	prev := s.lastErr
	err := s.applyLocked(ctx, s.state, false)
	s.lastErr = ""
	if err != nil {
		s.lastErr = status.Convert(err).Message()
		if s.lastErr != prev {
			s.diagnostic(ctx, "error", "Apply configuration", err)
		}
	} else if prev != "" {
		s.Log("info", "config applied after earlier failure")
	}
	if s.lastErr != prev {
		s.changes.notify()
	}
	return err
}

// subscriptionsChanged rebuilds after a refresh or removal: pinned configs may have
// moved, fallen back to proxy, or the selection may have followed a rotated config.
func (s *Server) subscriptionsChanged(ctx context.Context) {
	ctx = context.WithoutCancel(ctx) // the servers are saved already, whoever asked for it
	s.mu.Lock()
	s.resetRetryLocked() // what failed before may work with the new servers
	_ = s.reconcileLocked(ctx)
	s.mu.Unlock()
	s.refreshSubscriptionCounts()
}

// subscriptionsRefreshed is subscriptionsChanged for a scheduled refresh that brought the
// same servers. A config that failed before would fail again, and each try can drop every
// connection, so when to try it stays with retryLocked.
func (s *Server) subscriptionsRefreshed(ctx context.Context) {
	s.mu.Lock()
	if s.lastErr == "" {
		_ = s.reconcileLocked(ctx)
	} else {
		s.changes.notify() // the time of the refresh is new
	}
	s.mu.Unlock()
	s.refreshSubscriptionCounts()
}

// activeServer and resolveTarget read the servers as they are, or as the setup that is being
// applied leaves them. Both expect s.mu held.
func (s *Server) activeServer() (subs.Active, error) {
	if s.draft != nil {
		return s.draft.Active()
	}
	return s.subs.Active()
}

func (s *Server) resolveTarget(t store.Target) (subs.Config, bool) {
	if s.draft != nil {
		return s.draft.Find(t.SubscriptionID, t.ConfigID, t.Name)
	}
	return s.subs.Find(t.SubscriptionID, t.ConfigID, t.Name)
}

func toStatus(err error) error {
	if _, ok := status.FromError(err); ok {
		return err // already a gRPC status
	}
	switch {
	case errors.Is(err, store.ErrInvalid), errors.Is(err, subs.ErrInvalid), errors.Is(err, order.ErrInvalid), errors.Is(err, xray.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, store.ErrNotFound), errors.Is(err, subs.ErrNotFound), errors.Is(err, order.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, store.ErrExists), errors.Is(err, subs.ErrExists):
		return status.Error(codes.AlreadyExists, err.Error())
	case errors.Is(err, store.ErrInUse), errors.Is(err, xray.ErrNotRunning):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, subs.ErrChanged):
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, subs.ErrFetch):
		return status.Error(codes.Unavailable, err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	default:
		return status.Error(codes.Internal, err.Error())
	}
}

// logDir is where Xray writes its error log. A root daemon keeps it where only root can
// write: Xray opens the file by path, and in the user's directory a link could point it
// at any file. Without a safe place the log stays on stdout.
func (s *Server) logDir() string {
	if !s.id.Privileged {
		return s.dir
	}
	dir := paths.PrivilegedLogDir(s.id.UID)
	if dir == "" { // no protected privileged log directory: never use the user's path
		return ""
	}
	// The run directory is shared with the socket, which the user must reach: 0755.
	if paths.EnsureRootDir(paths.PrivilegedRunDir, 0, 0o755) != nil || paths.EnsureRootDir(dir, 0, 0o700) != nil {
		log.Printf("xray's error log is off: %s isn't a directory only root controls", dir)
		return ""
	}
	return dir
}

// handoverWait bounds how long a boot gives the daemon it replaced to close its
// listeners. Xray is closed in BeginShutdown before that daemon answers, and a process
// that has been signalled needs a moment more to be reaped; past this the port belongs to
// somebody else and the failure is real.
//
// It is a variable so the tests that must see a real timeout can shorten it.
var handoverWait = 5 * time.Second

// handoverPatience waits out a port the daemon this one replaced is still letting go of.
//
// A supervisor's stop answers before the old daemon has closed Xray's listeners: launchd
// returns once the job is gone, systemd once the unit is dead, and the app starts the
// bundle daemon the moment the removal returns. So the new daemon can probe the proxy port
// a beat too early and report "address already in use" about masir's own proxy — the
// failure a person saw while removing the service, which no other program had caused.
//
// It only waits when this daemon holds the proxy, i.e. it starts it: a config change made
// later (a new port typed into Settings, an inbound added) reports a busy port at once,
// because then there is no previous daemon to blame and a wait would only hide it.
func (s *Server) handoverPatience(ctx context.Context, st store.State, err error) error {
	if err == nil || !s.heldPorts.Load() {
		return err
	}
	// One wait per daemon. A port that stays taken is another program's, and every later
	// apply (a retry, a settings change) must report it instead of sitting through five
	// more seconds of it.
	s.heldPorts.Store(false)
	if waitErr := ports.WaitFreeContext(ctx, st, handoverWait); waitErr != nil {
		return errors.Join(err, fmt.Errorf("still taken after %s: %w", handoverWait, waitErr))
	}
	s.Log("info", "the daemon this one replaced let go of its ports")
	return nil
}

// probePorts fails when a port Xray will bind is already taken, before it starts. A bind
// failure after Xray's API feature has started makes xray-core's commander race its own
// Close (it reads its gRPC server from a goroutine while Close nils it), which is a
// nil-pointer crash in a goroutine the daemon can't recover. See the call in
// applyLockedWithCollection.
//
// The addresses live in ports.Busy, which the CLI also asks while a service hands over: a
// port this daemon will bind is a port the previous one has to have let go of.
func probePorts(st store.State) error { return ports.Busy(st) }

// applyXray keeps the shutdown check and start atomic with shutdown's final Close.
func (s *Server) applyXray(ctx context.Context, p *xray.Profile) error {
	s.xrayMu.Lock()
	defer s.xrayMu.Unlock()
	if s.shuttingDown.Load() {
		return status.Error(codes.Unavailable, "the daemon is shutting down")
	}
	return s.xray.Apply(ctx, p)
}
