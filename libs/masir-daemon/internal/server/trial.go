package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/startrequest"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Bounds for a trial, in seconds: long enough to read a question, short enough that a
// person who lost their way to this machine waits for it.
const (
	minTrialSeconds = 5
	maxTrialSeconds = 600
)

// tunTrial is a tunnel that is on until somebody shows that they still reach this machine.
// The daemon ends it by itself, because a client whose session the tunnel cut off can't.
//
// While it lasts, Server.state is what runs, and the files hold what comes after it if nobody
// confirms (see saved). So a restart, a crash or a reboot goes back too.
type tunTrial struct {
	id               string
	power, tun, idle bool // what comes back
	ends             time.Time
	timer            *time.Timer
}

// goBackTo sets what comes back from what was there. That is never a tunnel that is on: the
// next start would bring it up with nobody to confirm it, and keep the person out for good.
func (t *tunTrial) goBackTo(set store.Settings, idle bool) {
	t.power, t.tun, t.idle = set.Power, set.Tun && !set.Power, idle
}

// saved is st as the files should have it: without the trial. A nil trial changes nothing.
func (t *tunTrial) saved(st store.State) store.State {
	if t != nil {
		st.Settings.Power, st.Settings.Tun = t.power, t.tun
	}
	return st
}

// StartTunTrial turns masir on in TUN mode until EndTunTrial keeps it or time runs out.
func (s *Server) StartTunTrial(ctx context.Context, req *pb.StartTunTrialRequest) (*pb.StartTunTrialResponse, error) {
	if req.Seconds < minTrialSeconds || req.Seconds > maxTrialSeconds {
		return nil, status.Errorf(codes.InvalidArgument, "a trial lasts %d to %d seconds", minTrialSeconds, maxTrialSeconds)
	}
	if !s.id.Privileged {
		return nil, rootRequired()
	}
	id, err := s.startTrial(ctx, time.Duration(req.Seconds)*time.Second)
	if err != nil {
		return nil, err
	}
	return &pb.StartTunTrialResponse{TrialId: id}, nil
}

func (s *Server) startTrial(ctx context.Context, lasts time.Duration) (string, error) {
	t := &tunTrial{id: rand.Text()}
	var before *tunTrial // the trial this one replaces
	nothingToTry := false
	err := s.changeWith(ctx, "", func(st *store.State) error {
		if nothingToTry {
			return errNothingToTry
		}
		st.Settings.Power, st.Settings.Tun = true, true
		return nil
	}, changeHooks{
		begin: func() {
			before = s.trial
			set := s.state.Settings
			nothingToTry = before == nil && set.Power && set.Tun && !s.idle.Load() && s.running.tun && s.lastErr == ""
			if nothingToTry {
				return
			}
			if before != nil {
				t.power, t.tun, t.idle = before.power, before.tun, before.idle
			} else {
				t.goBackTo(set, s.idle.Load())
			}
			s.trial = t
			s.idle.Store(false)
		},
		abort: func() {
			if nothingToTry {
				return
			}
			s.trial = before
			s.idle.Store(before == nil && t.idle)
		},
		commit: func(store.State) {
			if before != nil {
				before.timer.Stop()
			}
			s.trialFromIdle.Store(t.idle)
			s.startTrialClock(t, lasts)
		},
	})
	if errors.Is(err, errNothingToTry) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	s.Log("info", fmt.Sprintf("tunnel turned on for %s, until it is confirmed", lasts))
	return t.id, nil
}

// startTrialClock ends t after lasts. Expects s.mu held.
func (s *Server) startTrialClock(t *tunTrial, lasts time.Duration) {
	t.ends = time.Now().Add(lasts)
	t.timer = time.AfterFunc(lasts, func() { s.trialExpired(t) })
	s.changes.notify() // the apply told watchers before there was an end to report
}

// mayTunnel is a variable for tests, whose daemon isn't root.
var mayTunnel = func(id identity.Identity) bool { return id.Privileged }

// tryAtBootLocked puts the saved tunnel on trial when a person's command started this daemon
// and waits to have it confirmed; nil when nobody does, as at a boot of the machine or when a
// service manager brings a crashed daemon back. The caller applies s.state, then starts the
// clock. Expects s.mu held.
func (s *Server) tryAtBootLocked() (*tunTrial, time.Duration) {
	set := s.state.Settings
	if s.idle.Load() || !mayTunnel(s.id) || !set.Power || !set.Tun {
		return nil, 0
	}
	req, ok := startrequest.Live(s.dir)
	if !ok {
		return nil, 0
	}
	t := &tunTrial{id: req.ID}
	t.goBackTo(set, false)
	// Before the tunnel comes up, so that no way for this daemon to end leaves a tunnel to
	// the next one.
	without := t.saved(s.state)
	if err := store.SaveDiff(s.dir, s.state, without); err != nil {
		s.state = without
		s.Log("error", "the tunnel stays off, because it couldn't be tried safely: save state: "+err.Error())
		return nil, 0
	}
	// The next daemon has nothing to try. A file that can't be removed doesn't change that.
	_ = userfs.Remove(startrequest.Path(s.dir))
	s.trial = t
	return t, time.Duration(min(max(req.Seconds, minTrialSeconds), maxTrialSeconds)) * time.Second
}

// errNothingToTry stops a trial of a tunnel that is on and saved already. It is a status so
// that changeWith passes it on as it is.
var errNothingToTry = status.Error(codes.AlreadyExists, "the tunnel is on already")

// EndTunTrial keeps the tunnel, or turns it off without waiting for the time to run out.
func (s *Server) EndTunTrial(ctx context.Context, req *pb.EndTunTrialRequest) (*pb.EndTunTrialResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.trial
	if t == nil || t.id != req.TrialId {
		return nil, trialOver()
	}
	if !req.Keep {
		s.rollbackTrialLocked("it wasn't kept")
		return &pb.EndTunTrialResponse{}, nil
	}
	if err := store.SaveDiff(s.dir, t.saved(s.state), s.state); err != nil {
		// It goes on being a trial, and so ends: what runs mustn't outlive what is saved.
		return nil, status.Error(codes.Internal, "save state: "+err.Error())
	}
	s.dropTrialLocked()
	s.changes.notify()
	if !t.power || t.idle {
		s.trackLocked(s.state, "power_changed", map[string]any{"on": true, "tun": s.state.Settings.Tun})
	}
	if !t.tun {
		s.trackLocked(s.state, "tun_changed", map[string]any{"enabled": true})
	}
	s.Log("info", "the tunnel is confirmed and stays on")
	return &pb.EndTunTrialResponse{}, nil
}

func trialOver() error {
	st := status.New(codes.FailedPrecondition, "this trial of the tunnel has ended")
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "TRIAL_OVER"}); err == nil {
		st = d
	}
	return st.Err()
}

func (s *Server) trialExpired(t *tunTrial) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Shutdown closes Xray itself, and the files never had the trial.
	if s.trial != t || s.shuttingDown.Load() {
		return
	}
	s.rollbackTrialLocked("nobody confirmed it in time")
}

// rollbackTrialLocked goes back to what was there before the trial. Whatever else goes
// wrong, the tunnel is down when it returns. Expects s.mu held and a trial.
func (s *Server) rollbackTrialLocked(why string) {
	t := s.trial
	s.state = t.saved(s.state)
	s.dropTrialLocked()
	s.idle.Store(t.idle)
	ctx := context.Background()
	if err := s.applyLocked(ctx, s.state, false); err != nil {
		// Xray puts back what ran when a change fails, and that was the tunnel.
		s.xrayMu.Lock()
		err = errors.Join(err, s.xray.Close())
		s.xrayMu.Unlock()
		s.running = running{}
		s.recordApplyFailureLocked(ctx, "Turn the tunnel off again", err)
	}
	s.Log("warn", "the tunnel was turned off again: "+why)
}

// dropTrialLocked forgets the trial, leaving what runs. Expects s.mu held.
func (s *Server) dropTrialLocked() {
	s.trial.timer.Stop()
	s.trial = nil
	s.trialFromIdle.Store(false)
}

// endingTrial adds to hooks that the change ends a trial, which is stored in *ended: what a
// person asks for outside the trial is their choice, and is saved whole.
func (s *Server) endingTrial(ended **tunTrial, hooks changeHooks) changeHooks {
	begin, abort, commit := hooks.begin, hooks.abort, hooks.commit
	hooks.begin = func() {
		*ended, s.trial = s.trial, nil
		if begin != nil {
			begin()
		}
	}
	hooks.abort = func() {
		s.trial = *ended
		if abort != nil {
			abort()
		}
	}
	hooks.commit = func(st store.State) {
		if t := *ended; t != nil {
			t.timer.Stop()
			s.trialFromIdle.Store(false)
			s.changes.notify()
		}
		if commit != nil {
			commit(st)
		}
	}
	return hooks
}
