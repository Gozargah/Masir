package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// exitService is where the exit hop's outside parties are and how long they get. Fixed
// before Boot; the tests put a fake in its place.
type exitService struct {
	api string // WARP's registration service; empty means Cloudflare's
	// trace answers with the address and country it was asked from, and whether the request
	// came through WARP.
	trace           string
	registerTimeout time.Duration
	exitTimeout     time.Duration // as long as Xray tries to reach WARP
	otherAfter      time.Duration // how long one transport has before the other is tried too
	serverTimeout   time.Duration
	recheckDown     time.Duration
	recheckUp       time.Duration
	retryHTTP3      time.Duration // how long HTTP/2 stays before HTTP/3 gets another chance
	retryHTTP3Max   time.Duration
}

var cloudflareExit = exitService{
	trace:           "https://www.cloudflare.com/cdn-cgi/trace",
	registerTimeout: 30 * time.Second,
	exitTimeout:     10 * time.Second,
	otherAfter:      4 * time.Second,
	serverTimeout:   8 * time.Second,
	recheckDown:     15 * time.Second,
	recheckUp:       2 * time.Minute,
	retryHTTP3:      10 * time.Minute,
	retryHTTP3Max:   6 * time.Hour,
}

// exitHop is what the daemon knows about the exit hop. Guarded by Server.mu.
type exitHop struct {
	device      *warp.Device // nil when none can be used; deviceErr says why
	deviceErr   error
	blocked     bool // see keepExitLocked
	registering bool
	registerErr string                // why the last registration failed, until the setting changes
	routes      map[string]*exitRoute // by server; see exitRouteLocked
	// turnedOff counts how often somebody chose no hop. A request to turn it on may wait for
	// a registration, and must not undo a choice that was made after it.
	turnedOff int
	// comesOn ends when the hop comes on the next time, for what must not go on then. It is
	// nil while nobody waits for it.
	comesOn     context.Context
	tellComesOn context.CancelFunc

	// path is the hop that runs, with the server it is behind; empty when none runs. What
	// follows is about that path, and is dropped with it.
	path        string
	dialer      string // the outbound it goes through
	route       *exitRoute
	health      pb.ExitHopState
	healthErr   string
	ip, country string
	checkedAt   time.Time
	cancelCheck context.CancelFunc // ends the check that is under way
}

func (h *exitHop) reset(path string) {
	if h.cancelCheck != nil {
		h.cancelCheck()
		h.cancelCheck = nil
	}
	h.path, h.health, h.healthErr = path, pb.ExitHopState_EXIT_HOP_STATE_CHECKING, ""
	h.ip, h.country, h.checkedAt = "", "", time.Time{}
}

// exitRoute is how WARP is reached through one server. HTTP/3 is the better one, and whether
// a server carries the UDP it needs shows only in use. So the hop starts with HTTP/3, and
// moves to the other transport only when its own got no answer in time and the other was just
// seen to. That is all it proves: HTTP/3 may only have been slow, so it gets other chances. What was found is remembered per server for as long as the daemon runs.
type exitRoute struct {
	udp  bool // false for a server that never carries UDP, which has only HTTP/2
	over warp.Transport
	// While over HTTP/2, HTTP/3 is tried again at retry. Moving ends connections, so each time
	// it turns out not to last, wait doubles.
	retry time.Time
	wait  time.Duration
	since time.Time // when it last moved to HTTP/3
}

func (r *exitRoute) move(to warp.Transport, now time.Time, svc exitService) {
	r.over = to
	if to == warp.HTTP3 {
		r.since = now
		return
	}
	if !r.since.IsZero() && now.Sub(r.since) > r.wait {
		r.wait = 0 // it did last
	}
	r.postpone(now, svc)
}

// postpone puts off the next try of HTTP/3.
func (r *exitRoute) postpone(now time.Time, svc exitService) {
	r.wait = min(max(2*r.wait, svc.retryHTTP3), svc.retryHTTP3Max)
	r.retry = now.Add(r.wait)
}

// exitRouteLocked is the route through the selected server. A server whose config changes is
// another server. Expects s.mu held.
func (s *Server) exitRouteLocked(active subs.Active) *exitRoute {
	id := sha256.New()
	if active.Profile != nil {
		_ = json.NewEncoder(id).Encode(active.Profile)
	} else {
		_, _ = id.Write(active.Outbound)
	}
	key := string(id.Sum(nil))
	if r := s.exit.routes[key]; r != nil {
		return r
	}
	r := &exitRoute{over: warp.HTTP2}
	if r.udp, _ = compose.ExitServer(active.Outbound, active.Profile); r.udp {
		r.over = warp.HTTP3
	}
	if s.exit.routes == nil {
		s.exit.routes = map[string]*exitRoute{}
	}
	s.exit.routes[key] = r
	return r
}

// loadExitDeviceLocked reads the saved device. Expects s.mu held.
func (s *Server) loadExitDeviceLocked() *warp.Device {
	d, err := warp.Load(s.dir)
	s.exit.device, s.exit.deviceErr = nil, err
	if err == nil {
		s.exit.device = &d
	}
	return s.exit.device
}

// exitLocked is the hop st asks for. A device that can't be read still makes a hop, one
// that lets nothing out: the person asked not to be seen leaving from the server.
func (s *Server) exitLocked(st store.State, active subs.Active) *compose.Exit {
	if st.Settings.ExitHop != store.ExitHopWARP {
		return nil
	}
	return &compose.Exit{Device: s.loadExitDeviceLocked(), Over: s.exitRouteLocked(active).over}
}

func (s *Server) exitHopOn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Settings.ExitHop == store.ExitHopWARP
}

// mayProbe refuses to test the latency of a config without a proxy server while the hop is on.
// The request would leave from the person's own address, for one that the config may choose.
func (s *Server) mayProbe(c subs.Config) error {
	if _, err := compose.ExitServer(c.Outbound, c.Profile); err != nil && s.exitHopOn() {
		return errors.New(failure.NotTested + ": this config has no proxy server in it, and the exit hop is on")
	}
	return nil
}

// untilExitHop is a context that ends when the hop comes on, also when it is on now and goes
// off first: what was prepared in between may leave directly.
func (s *Server) untilExitHop() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exit.comesOn == nil {
		s.exit.comesOn, s.exit.tellComesOn = context.WithCancel(context.Background())
	}
	return s.exit.comesOn
}

// exitServerLocked refuses the hop without a selected server that can carry it.
func (s *Server) exitServerLocked() error {
	active, err := s.subs.Active()
	if err != nil {
		return err
	}
	if len(active.Outbound) == 0 && active.Profile == nil {
		return status.Error(codes.FailedPrecondition, "select a server before turning the exit hop on")
	}
	_, err = compose.ExitServer(active.Outbound, active.Profile)
	return exitRefusal(err)
}

func exitRefusal(err error) error {
	if errors.Is(err, compose.ErrExitServer) {
		return status.Error(codes.FailedPrecondition, err.Error()+". Select another server, or turn the exit hop off")
	}
	return err
}

// prepareExit gets a device before the hop is first turned on.
func (s *Server) prepareExit(ctx context.Context) error {
	usable := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.exitServerLocked(); err != nil {
			return false, err
		}
		return s.loadExitDeviceLocked() != nil, nil
	}
	if ok, err := usable(); ok || err != nil {
		return err
	}
	s.exitRegister.Lock()
	defer s.exitRegister.Unlock()
	if err := ctx.Err(); err != nil {
		return err // taken back while it waited; one that has begun goes on, see registerExit
	}
	// Somebody else may have asked for the same while this call waited.
	if ok, err := usable(); ok || err != nil {
		return err
	}
	d, err := s.registerExit(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveExitDeviceLocked(d); err != nil {
		s.giveUpDevice(d)
		return err
	}
	return nil
}

// giveUpDevice removes a device that Masir no longer uses from Cloudflare, through the
// selected server. It is only tidiness, so nobody waits for it and a failure changes nothing.
func (s *Server) giveUpDevice(d warp.Device) {
	go func() {
		ctx, cancel := context.WithTimeout(s.shutdownCtx, s.exitService.registerTimeout)
		defer cancel()
		if err := s.warpService().Delete(ctx, d); err != nil {
			s.Log("info", "a WARP device that isn't used any more is still registered: "+err.Error())
		}
	}()
}

func (s *Server) saveExitDeviceLocked(d warp.Device) error {
	if err := warp.Save(s.dir, d); err != nil {
		s.exit.registerErr = "save the WARP device: " + err.Error()
		return status.Error(codes.Internal, s.exit.registerErr)
	}
	s.loadExitDeviceLocked()
	return nil
}

// registerExit asks Cloudflare for a device, through the selected server and by no other
// way: Cloudflare would otherwise learn the person's own address together with the keys.
// DialExitServer holds to that when the selection changes meanwhile; the check here says what
// to do about it. Expects s.exitRegister held, and s.mu not.
func (s *Server) registerExit(ctx context.Context) (warp.Device, error) {
	if s.xray.Running() && !s.xray.HasSelection() {
		return warp.Device{}, status.Error(codes.FailedPrecondition, "select a server first: a WARP device is registered through it")
	}
	if !s.xray.HasSelection() {
		return warp.Device{}, status.Error(codes.FailedPrecondition,
			"turn masir on first: a WARP device is registered through your server, never directly")
	}
	s.mu.Lock()
	err := s.exitServerLocked()
	s.mu.Unlock()
	if err != nil {
		return warp.Device{}, toStatus(err)
	}
	s.setRegistering(true, "")
	// Not the caller's context: a device that Cloudflare has made is worth saving even when
	// the caller has gone.
	ctx, stop := s.stoppingContext(context.WithoutCancel(ctx))
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, s.exitService.registerTimeout)
	defer cancel()
	d, err := s.warpService().Register(ctx)
	if err != nil {
		s.setRegistering(false, err.Error())
		s.diagnostic(ctx, "warn", "Register WARP device", err)
		return warp.Device{}, status.Error(codes.Unavailable, err.Error())
	}
	s.setRegistering(false, "")
	s.Log("info", "WARP device registered")
	return d, nil
}

func (s *Server) setRegistering(on bool, failure string) {
	s.mu.Lock()
	s.exit.registering, s.exit.registerErr = on, failure
	s.mu.Unlock()
	s.changes.notify()
}

func (s *Server) warpService() warp.Service {
	return warp.Service{Client: throughDialer(s.xray.DialExitServer), URL: s.exitService.api}
}

func throughDialer(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
}

// RenewExitDevice replaces the saved device, for a person whose device stopped working or
// who wants to look like another one. Nothing else ever replaces it.
func (s *Server) RenewExitDevice(ctx context.Context, _ *pb.RenewExitDeviceRequest) (*pb.RenewExitDeviceResponse, error) {
	if !s.exitRegister.TryLock() {
		return nil, status.Error(codes.Aborted, "a WARP device is already being registered")
	}
	defer s.exitRegister.Unlock()
	next, err := s.registerExit(ctx)
	if err != nil {
		return nil, err
	}
	old, err := s.replaceExitDevice(ctx, next)
	if err != nil {
		s.mu.Lock()
		saved := s.exit.device
		s.mu.Unlock()
		if saved == nil || saved.ID != next.ID { // without one from before, it stays
			s.giveUpDevice(next)
		}
		return nil, err
	}
	if old != nil {
		s.giveUpDevice(*old)
	}
	return &pb.RenewExitDeviceResponse{}, nil
}

// replaceExitDevice saves next and brings it up, or puts the previous device back.
func (s *Server) replaceExitDevice(ctx context.Context, next warp.Device) (old *warp.Device, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old = s.loadExitDeviceLocked()
	if err := s.saveExitDeviceLocked(next); err != nil {
		return nil, err
	}
	defer s.changes.notify()
	if s.state.Settings.ExitHop != store.ExitHopWARP {
		return old, nil
	}
	if err := s.applyLocked(ctx, s.state, true); err != nil {
		if old != nil {
			if err := s.saveExitDeviceLocked(*old); err != nil {
				s.Log("warn", err.Error())
			}
		}
		if again := s.applyLocked(context.WithoutCancel(ctx), s.state, false); again != nil {
			s.recordApplyFailureLocked(ctx, "Restore previous configuration", again)
		}
		return nil, err
	}
	return old, nil
}

// hideExitKey removes the device's private key from the config people read, copy and send.
func (s *Server) hideExitKey(config []byte) []byte {
	if s.exit.device == nil {
		return config
	}
	return bytes.ReplaceAll(config, []byte(s.exit.device.PrivateKey), []byte("hidden, see "+warp.File))
}

// exitAppliedLocked notes the hop in what runs after an apply, and has it checked. p is nil
// when nothing runs. Expects s.mu held.
func (s *Server) exitAppliedLocked(p *xray.Profile, active subs.Active) {
	s.exit.blocked = false
	path := ""
	if p != nil {
		path = p.ExitPath()
	}
	if path != s.exit.path {
		s.exit.reset(path)
	}
	if path != "" {
		s.exit.dialer, s.exit.route = p.ExitDialer(), s.exitRouteLocked(active)
		select {
		case s.exitKick <- struct{}{}:
		default:
		}
	}
}

// keepExitLocked blocks proxied traffic when the saved setting asks for the hop and what runs
// has none. That is left when turning the hop off couldn't be saved and the config with it
// doesn't come back. Direct traffic and the tunnel go on, and so do the retries. Expects s.mu
// held.
func (s *Server) keepExitLocked(ctx context.Context) {
	if s.state.Settings.ExitHop != store.ExitHopWARP || !s.xray.Running() || s.xray.HasExit() {
		return
	}
	// A rule that names the selected server went through the hop too.
	server := func(string) bool { return false }
	if a, err := s.subs.Active(); err == nil && a.ConfigID != "" {
		server = func(tag string) bool {
			return tag == "sub-"+a.SubscriptionID+"-"+a.ConfigID || strings.HasPrefix(tag, "masir-profile/"+a.SubscriptionID+"/"+a.ConfigID+"/")
		}
	}
	s.xray.CutSelected(context.WithoutCancel(ctx), server)
	s.exit.blocked = true
	s.Log("warn", "exit hop: "+exitBlocked+". Proxied traffic is blocked")
}

const exitBlocked = "Masir couldn't bring the exit hop back"

func (s *Server) exitStatusLocked() *pb.ExitHopStatus {
	h := &s.exit
	st := &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_OFF, HasDevice: h.device != nil, Error: h.registerErr}
	on := s.state.Settings.ExitHop == store.ExitHopWARP
	switch {
	case h.registering:
		st.State, st.Error = pb.ExitHopState_EXIT_HOP_STATE_REGISTERING, ""
	case !on:
	case h.blocked && s.xray.Running():
		st.State, st.Error = pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, exitBlocked
	case h.device == nil:
		st.State = pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE
		if st.Error == "" && h.deviceErr != nil {
			st.Error = h.deviceErr.Error()
		}
	case h.path == "":
		st.State, st.Error = pb.ExitHopState_EXIT_HOP_STATE_IDLE, ""
	default:
		st.State, st.Error, st.Ip, st.Country = h.health, h.healthErr, h.ip, h.country
		st.CheckedAtMs = unixMilli(h.checkedAt)
		st.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP3
		if h.route.over == warp.HTTP2 {
			st.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP2
		}
	}
	if on {
		for _, rr := range s.resolved {
			switch {
			case rr.OutboundTag == xray.ExitTag || rr.FellBack:
			case rr.Rule.Target.Kind == store.TargetConfig, rr.Rule.Target.Kind == store.TargetOutbound:
				st.OtherExitRules++
			}
		}
	}
	return st
}

// watchExit keeps asking whether the hop works, until ctx is done. Nothing else would show
// it: the server's own latency test passes on a server that WARP can't be reached from.
func (s *Server) watchExit(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownCtx.Done():
			return
		case <-s.exitKick:
		case <-timer.C:
		}
		if wait := s.checkExit(ctx); wait > 0 {
			timer.Reset(wait)
		} else {
			timer.Stop()
		}
	}
}

// exitRun is the hop a check is about.
type exitRun struct {
	path, dialer string
	device       *warp.Device
	route        exitRoute
	was          pb.ExitHopState
}

const warpDown = "the server answers, but WARP behind it doesn't"

// checkExit asks once and says when to ask again; zero means when something changes.
func (s *Server) checkExit(ctx context.Context) time.Duration {
	ctx, stop := s.stoppingContext(ctx)
	defer stop()
	s.mu.Lock()
	if s.exit.path == "" {
		s.mu.Unlock()
		return 0
	}
	run := exitRun{path: s.exit.path, dialer: s.exit.dialer, device: s.exit.device, route: *s.exit.route, was: s.exit.health}
	s.exit.cancelCheck = stop
	s.mu.Unlock()

	seen, otherWorks, err := s.askExit(ctx, run)
	if otherWorks {
		s.moveExit(ctx, run)
		// When it moved, this is about a path that is gone, and is dropped.
		s.settleExit(ctx, run, pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, warpDown, trace{})
		return s.exitService.recheckDown
	}
	state, failure := pb.ExitHopState_EXIT_HOP_STATE_UP, ""
	switch {
	case err == nil && !seen.warp:
		state, failure = pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, "Cloudflare answers, but not as WARP. Try a new WARP device"
	case err != nil:
		state, failure = pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN, "the selected server doesn't answer"
		if _, err := s.askTrace(ctx, s.xray.DialExitServer, s.exitService.serverTimeout); err == nil {
			state, failure = pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, warpDown
		}
	}
	if !s.settleExit(ctx, run, state, failure, seen) {
		return s.exitService.recheckDown // about a path that is gone; the new one has asked for its own check
	}
	if state != pb.ExitHopState_EXIT_HOP_STATE_UP {
		return s.exitService.recheckDown
	}
	if r := run.route; r.udp && r.over == warp.HTTP2 && !time.Now().Before(r.retry) {
		s.retryHTTP3(ctx, run)
	}
	return s.exitService.recheckUp
}

// settleExit records what a check found, unless the path changed under it.
func (s *Server) settleExit(ctx context.Context, run exitRun, state pb.ExitHopState, failure string, seen trace) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.exit.path != run.path {
		return false
	}
	changed := s.exit.health != state || s.exit.healthErr != failure
	if state != pb.ExitHopState_EXIT_HOP_STATE_UP {
		seen = trace{}
	}
	changed = changed || s.exit.ip != seen.ip || s.exit.country != seen.country
	s.exit.health, s.exit.healthErr, s.exit.ip, s.exit.country = state, failure, seen.ip, seen.country
	s.exit.checkedAt = time.Now()
	if state != run.was {
		// The log can be copied into a report, so it never says the address.
		if state == pb.ExitHopState_EXIT_HOP_STATE_UP {
			s.Log("info", "exit hop: traffic leaves through WARP, over "+run.route.over.String())
		} else {
			s.Log("warn", "exit hop: "+failure+". Proxied traffic is blocked")
		}
	}
	if changed {
		s.changes.notify()
	}
	return true
}

// askExit asks through the hop. If it gets no answer for a while, it also asks through a
// second hop over the other transport. otherWorks means that only that one answered.
func (s *Server) askExit(ctx context.Context, run exitRun) (seen trace, otherWorks bool, err error) {
	ask := func(ctx context.Context) (trace, error) {
		return s.askTrace(ctx, s.xray.DialExit, s.exitService.exitTimeout)
	}
	session := s.xray.ExitSession()
	if run.was == pb.ExitHopState_EXIT_HOP_STATE_UP {
		if seen, err = ask(ctx); err == nil || ctx.Err() != nil {
			return seen, false, err
		}
	}
	if run.was != pb.ExitHopState_EXIT_HOP_STATE_CHECKING {
		// Its connection may have died with the network it was made on, which says nothing
		// about the transport.
		if err := s.xray.ResetExit(ctx, session); err != nil {
			return trace{}, false, err
		}
	}
	if !run.route.udp {
		seen, err = ask(ctx)
		return seen, false, err
	}

	ctx, cancel := context.WithCancel(ctx)
	type answer struct {
		seen trace
		err  error
	}
	hop := make(chan answer, 1)
	go func() {
		seen, err := ask(ctx)
		hop <- answer{seen, err}
	}()
	var other chan error // nil until the other transport is tried
	defer func() {
		cancel()
		if other != nil {
			<-other // closed once its hop is gone
		}
	}()
	try := func() {
		if other != nil {
			return
		}
		done := make(chan error, 1)
		other = done
		go func() {
			defer close(done)
			done <- s.tryExit(ctx, run, run.route.over.Other())
		}()
	}
	wait := time.NewTimer(s.exitService.otherAfter)
	defer wait.Stop()
	tried := false
	for {
		var trial <-chan error
		if !tried {
			trial = other
		}
		select {
		case a := <-hop:
			if a.err == nil {
				return a.seen, false, nil
			}
			err, hop = a.err, nil
			if tried || ctx.Err() != nil {
				return trace{}, false, err
			}
			try()
		case <-wait.C:
			try()
		case failed := <-trial:
			tried = true
			if failed == nil && ctx.Err() == nil {
				return trace{}, true, nil
			}
			if hop == nil {
				return trace{}, false, err
			}
		}
	}
}

// tryExit reports whether a hop over the given transport would work, next to the one that runs.
func (s *Server) tryExit(ctx context.Context, run exitRun, over warp.Transport) error {
	if run.device == nil {
		return warp.ErrNoDevice
	}
	hop, err := run.device.Outbound(xray.ExitTag, run.dialer, over)
	if err != nil {
		return err
	}
	return s.xray.TryExit(ctx, hop, func(dial func(ctx context.Context, network, addr string) (net.Conn, error)) error {
		seen, err := s.askTrace(ctx, dial, s.exitService.exitTimeout)
		if err == nil && !seen.warp {
			err = errors.New("not through WARP")
		}
		return err
	})
}

// moveExit brings the hop up over the other transport. It is an apply like any other: the
// hop that runs is gone before the new one is there, and nothing leaves in between.
//
// It waits while what is saved fails to run. An apply would try that again and could drop
// every connection for it, so retryLocked decides when, and the next check after it moves.
func (s *Server) moveExit(ctx context.Context, run exitRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.exit.path != run.path || s.lastErr != "" {
		return
	}
	s.exit.cancelCheck = nil // the apply ends the check of the old path, and this is that check
	route := s.exit.route
	before := *route
	route.move(run.route.over.Other(), time.Now(), s.exitService)
	if route.over == warp.HTTP2 {
		s.Log("info", "exit hop: HTTP/3 got no answer through this server and HTTP/2 did. Going on over HTTP/2")
	} else {
		s.Log("info", "exit hop: HTTP/3 works through this server. Going on over it")
	}
	if err := s.reconcileLocked(ctx); err != nil {
		*route = before // what runs is what ran, or nothing; the failure is in the status and is retried
	}
}

// retryHTTP3 moves the hop back to HTTP/3 if that works by now.
func (s *Server) retryHTTP3(ctx context.Context, run exitRun) {
	if s.tryExit(ctx, run, warp.HTTP3) == nil {
		s.moveExit(ctx, run)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() == nil && s.exit.path == run.path {
		s.exit.route.postpone(time.Now(), s.exitService)
	}
}

type trace struct {
	ip, country string
	warp        bool
}

// askTrace asks Cloudflare who is asking, over dial.
func (s *Server) askTrace(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error), timeout time.Duration) (trace, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.exitService.trace, nil)
	if err != nil {
		return trace{}, err
	}
	resp, err := throughDialer(dial).Do(req)
	if err != nil {
		return trace{}, err
	}
	defer resp.Body.Close()
	var t trace
	lines := bufio.NewScanner(io.LimitReader(resp.Body, 16<<10))
	for lines.Scan() {
		key, value, _ := strings.Cut(lines.Text(), "=")
		switch key {
		case "ip":
			if ip := net.ParseIP(value); ip != nil {
				t.ip = ip.String()
			}
		case "loc":
			if len(value) == 2 {
				t.country = strings.ToUpper(value)
			}
		case "warp":
			t.warp = value == "on" || value == "plus"
		}
	}
	if err := lines.Err(); err != nil {
		return trace{}, err
	}
	if resp.StatusCode != http.StatusOK || t.ip == "" {
		return trace{}, errors.New("not a trace page")
	}
	return t, nil
}
