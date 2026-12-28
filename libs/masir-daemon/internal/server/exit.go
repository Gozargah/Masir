package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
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
	exitTimeout     time.Duration // lets WireGuard repeat a lost handshake, which it does after 5 s
	serverTimeout   time.Duration
	recheckDown     time.Duration
	recheckUp       time.Duration
}

var cloudflareExit = exitService{
	trace:           "https://www.cloudflare.com/cdn-cgi/trace",
	registerTimeout: 30 * time.Second,
	exitTimeout:     10 * time.Second,
	serverTimeout:   8 * time.Second,
	recheckDown:     15 * time.Second,
	recheckUp:       2 * time.Minute,
}

// exitHop is what the daemon knows about the exit hop. Guarded by Server.mu.
type exitHop struct {
	device      *warp.Device // nil when none can be used; deviceErr says why
	deviceErr   error
	registering bool
	registerErr string // why the last registration failed, until the setting changes

	// path is the hop that runs, with the server it is behind; empty when none runs. What
	// follows is about that path, and is dropped with it.
	path        string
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
func (s *Server) exitLocked(st store.State) *compose.Exit {
	if st.Settings.ExitHop != store.ExitHopWARP {
		return nil
	}
	return &compose.Exit{Device: s.loadExitDeviceLocked()}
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
	return exitRefusal(compose.CanCarryExit(active.Outbound, active.Profile))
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
	return s.saveExitDeviceLocked(d)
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
// Expects s.exitRegister held, and s.mu not.
func (s *Server) registerExit(ctx context.Context) (warp.Device, error) {
	if s.xray.Running() && !s.xray.HasSelection() {
		return warp.Device{}, status.Error(codes.FailedPrecondition, "select a server first: a WARP device is registered through it")
	}
	if !s.xray.HasSelection() {
		return warp.Device{}, status.Error(codes.FailedPrecondition,
			"turn masir on first: a WARP device is registered through your server, never directly")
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
		return nil, err
	}
	if old != nil {
		// Only tidiness, so nobody waits for it and a failure changes nothing.
		go func() {
			ctx, cancel := context.WithTimeout(s.shutdownCtx, s.exitService.registerTimeout)
			defer cancel()
			if err := s.warpService().Delete(ctx, *old); err != nil {
				s.Log("info", "the previous WARP device is still registered: "+err.Error())
			}
		}()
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

// exitAppliedLocked notes the hop that runs after an apply, and has it checked. Expects
// s.mu held.
func (s *Server) exitAppliedLocked(path string) {
	if path != s.exit.path {
		s.exit.reset(path)
	}
	if path != "" {
		select {
		case s.exitKick <- struct{}{}:
		default:
		}
	}
}

func (s *Server) exitStatusLocked() *pb.ExitHopStatus {
	h := &s.exit
	st := &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_OFF, HasDevice: h.device != nil, Error: h.registerErr}
	on := s.state.Settings.ExitHop == store.ExitHopWARP
	switch {
	case h.registering:
		st.State, st.Error = pb.ExitHopState_EXIT_HOP_STATE_REGISTERING, ""
	case !on:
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
// it: the server's own latency test passes on a server that drops WARP's packets.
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

// checkExit asks once and says when to ask again; zero means when something changes.
func (s *Server) checkExit(ctx context.Context) time.Duration {
	ctx, stop := s.stoppingContext(ctx)
	defer stop()
	s.mu.Lock()
	path, was := s.exit.path, s.exit.health
	if path == "" {
		s.mu.Unlock()
		return 0
	}
	s.exit.cancelCheck = stop
	s.mu.Unlock()

	seen, err := s.askTrace(ctx, s.xray.DialExit, s.exitService.exitTimeout)
	if err != nil && ctx.Err() == nil && was != pb.ExitHopState_EXIT_HOP_STATE_CHECKING {
		// Its connection may have died with the network it was made on.
		if resetErr := s.xray.ResetExit(ctx); resetErr == nil {
			seen, err = s.askTrace(ctx, s.xray.DialExit, s.exitService.exitTimeout)
		}
	}
	state, failure := pb.ExitHopState_EXIT_HOP_STATE_UP, ""
	switch {
	case err == nil && !seen.warp:
		state, failure = pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, "Cloudflare answers, but not as WARP. Try a new WARP device"
	case err != nil:
		state, failure = pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN, "the selected server doesn't answer"
		if _, err := s.askTrace(ctx, s.xray.DialExitServer, s.exitService.serverTimeout); err == nil {
			state = pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN
			failure = "the server answers, but WARP behind it doesn't. The server may block UDP, which WARP needs"
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.exit.path != path {
		return s.exitService.recheckDown // about a path that is gone; the new one has asked for its own check
	}
	s.exit.cancelCheck = nil
	changed := s.exit.health != state || s.exit.healthErr != failure
	if state != pb.ExitHopState_EXIT_HOP_STATE_UP {
		seen = trace{}
	}
	changed = changed || s.exit.ip != seen.ip || s.exit.country != seen.country
	s.exit.health, s.exit.healthErr, s.exit.ip, s.exit.country = state, failure, seen.ip, seen.country
	s.exit.checkedAt = time.Now()
	if state != was {
		// The log can be copied into a report, so it never says the address.
		if state == pb.ExitHopState_EXIT_HOP_STATE_UP {
			s.Log("info", "exit hop: traffic leaves through WARP")
		} else {
			s.Log("warn", "exit hop: "+failure+". Proxied traffic is blocked")
		}
	}
	if changed {
		s.changes.notify()
	}
	if state == pb.ExitHopState_EXIT_HOP_STATE_UP {
		return s.exitService.recheckUp
	}
	return s.exitService.recheckDown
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
