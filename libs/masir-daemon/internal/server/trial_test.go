package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/startrequest"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The daemon under test isn't root, so a trial runs the proxy without the TUN device. What
// is on trial, what is saved and what comes back are the same.

const longTrial = time.Minute

func try(t *testing.T, s *Server, lasts time.Duration) string {
	t.Helper()
	id, err := s.startTrial(context.Background(), lasts)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func endTrial(s *Server, id string, keep bool) error {
	_, err := s.EndTunTrial(context.Background(), &pb.EndTunTrialRequest{TrialId: id, Keep: keep})
	return err
}

// wantSaved checks what a restarted daemon would read.
func wantSaved(t *testing.T, s *Server, power, tun bool) {
	t.Helper()
	st, err := store.Load(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Settings.Power != power || st.Settings.Tun != tun {
		t.Fatalf("saved power=%v tun=%v, want power=%v tun=%v", st.Settings.Power, st.Settings.Tun, power, tun)
	}
}

func wantRuns(t *testing.T, s *Server, running, power, tun bool) {
	t.Helper()
	st := s.status()
	if st.XrayRunning != running || st.Settings.Power != power || st.Settings.Tun != tun {
		t.Fatalf("running=%v power=%v tun=%v, want running=%v power=%v tun=%v",
			st.XrayRunning, st.Settings.Power, st.Settings.Tun, running, power, tun)
	}
}

func waitTrialOver(t *testing.T, s *Server) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); s.status().TunTrialEndsAtMs != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the trial never ended")
		}
	}
}

func TestATrialIsSavedOnlyOnceKept(t *testing.T) {
	s := newTestServer(t)
	id := try(t, s, longTrial)
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, false, false)
	if s.status().TunTrialEndsAtMs == 0 {
		t.Fatal("status doesn't say that the tunnel is on trial")
	}
	if err := endTrial(s, id, true); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, true, true)
	if s.status().TunTrialEndsAtMs != 0 || s.trial != nil {
		t.Fatal("a kept tunnel is still on trial")
	}
}

func TestATrialNobodyConfirmsEnds(t *testing.T) {
	s := newTestServer(t)
	id := try(t, s, 100*time.Millisecond)
	waitTrialOver(t, s)
	wantRuns(t, s, false, false, false)
	wantSaved(t, s, false, false)
	if listening(uint32(s.state.Settings.ProxyPort)) {
		t.Fatal("the proxy still listens after the trial")
	}
	if err := endTrial(s, id, true); reasonOf(err) != "TRIAL_OVER" {
		t.Fatalf("a late confirmation = %v, want TRIAL_OVER", err)
	}
	wantSaved(t, s, false, false)
}

func TestATrialGoesBackToProxyMode(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	id := try(t, s, longTrial)
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, true, false)
	if err := endTrial(s, id, false); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, true, true, false)
	wantSaved(t, s, true, false)
}

// An idle daemon keeps masir down without touching the saved choice, and a trial that ends
// must leave both as they were.
func TestATrialOnAnIdleDaemonGoesBackToIdle(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	s.StartIdle()
	try(t, s, 100*time.Millisecond)
	if s.idle.Load() {
		t.Fatal("the daemon is idle although masir is on")
	}
	if !s.Idle() {
		t.Fatal("a restart during the trial wouldn't start idle again")
	}
	waitTrialOver(t, s)
	wantRuns(t, s, false, false, false)
	wantSaved(t, s, true, false)
	if !s.Idle() {
		t.Fatal("the daemon isn't idle again")
	}
}

// The tunnel was on and saved, but had failed to start. Going back to that would bring it up
// again and keep the person out.
func TestATrialNeverGoesBackToTheTunnel(t *testing.T) {
	s := newTestServer(t)
	s.state.Settings.Power, s.state.Settings.Tun = true, true
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	try(t, s, 100*time.Millisecond)
	waitTrialOver(t, s)
	wantRuns(t, s, true, true, false)
	s.mu.Lock()
	s.lastErr = "something"
	s.retryLocked(context.Background())
	s.mu.Unlock()
	wantRuns(t, s, true, true, false)
	wantSaved(t, s, true, false) // nor does the next start
}

func TestNothingIsOnTrialWhenTheTunnelIsOnAlready(t *testing.T) {
	s := newTestServer(t)
	if err := endTrial(s, try(t, s, longTrial), true); err != nil {
		t.Fatal(err)
	}
	s.running.tun = true // as it is for root
	if id := try(t, s, longTrial); id != "" || s.trial != nil {
		t.Fatalf("id = %q, trial = %v: a tunnel that was kept is on trial again", id, s.trial)
	}
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, true, true)
}

func TestARestartDuringATrialGoesBack(t *testing.T) {
	s := newTestServer(t)
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	try(t, s, longTrial)
	s.BeginShutdown()

	next := New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	t.Cleanup(func() { _ = next.xray.Close() })
	boot(context.Background(), t, next, s.dir)
	wantRuns(t, next, false, false, false)
	if next.status().TunTrialEndsAtMs != 0 {
		t.Fatal("the trial survived the restart")
	}
}

// The end of a trial applies a configuration, which mustn't start Xray after shutdown closed
// it: the daemon that comes next needs its ports.
func TestATrialThatEndsDuringShutdownStartsNothing(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	id := try(t, s, 200*time.Millisecond)
	s.BeginShutdown()
	time.Sleep(400 * time.Millisecond)
	if s.xray.Running() {
		t.Fatal("the end of the trial started Xray after shutdown")
	}
	_ = endTrial(s, id, false) // a client that gives up at the same moment
	if s.xray.Running() {
		t.Fatal("giving up the trial started Xray after shutdown")
	}
	wantSaved(t, s, true, false)
}

func TestASecondTrialReplacesTheFirst(t *testing.T) {
	s := newTestServer(t)
	first := try(t, s, 300*time.Millisecond)
	second := try(t, s, longTrial)
	if err := endTrial(s, first, true); reasonOf(err) != "TRIAL_OVER" {
		t.Fatalf("the first trial's confirmation = %v, want TRIAL_OVER", err)
	}
	time.Sleep(500 * time.Millisecond)
	wantRuns(t, s, true, true, true) // the first one's time is up, and isn't this one's
	if err := endTrial(s, second, false); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, false, false, false) // what was there before the first
	wantSaved(t, s, false, false)
}

// What a person asks for outside the trial is their choice: it ends the trial and is saved.
func TestAnExplicitChoiceEndsATrial(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		do                  func(*Server) error
		running, power, tun bool
	}{
		"on": {func(s *Server) error {
			_, err := s.SetPower(ctx, &pb.SetPowerRequest{On: true})
			return err
		}, true, true, true},
		"off": {func(s *Server) error {
			_, err := s.SetPower(ctx, &pb.SetPowerRequest{On: false})
			return err
		}, false, false, false},
		"proxy mode": {func(s *Server) error {
			_, err := s.SetTunEnabled(ctx, &pb.SetTunEnabledRequest{Enabled: false})
			return err
		}, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			try(t, s, 200*time.Millisecond)
			if err := c.do(s); err != nil {
				t.Fatal(err)
			}
			if s.status().TunTrialEndsAtMs != 0 {
				t.Fatal("still on trial")
			}
			time.Sleep(300 * time.Millisecond)
			wantRuns(t, s, c.running, c.power, c.tun)
			wantSaved(t, s, c.power, c.tun)
		})
	}
}

// Other changes made meanwhile are saved without the trial, and survive its end.
func TestASettingChangedDuringATrialIsKept(t *testing.T) {
	s := newTestServer(t)
	id := try(t, s, longTrial)
	port := uint32(freePort(t))
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{ProxyPort: &port}); err != nil {
		t.Fatal(err)
	}
	wantSaved(t, s, false, false)
	if err := endTrial(s, id, false); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, false, false, false)
	if st, err := store.Load(s.dir); err != nil || st.Settings.ProxyPort != int(port) || s.state.Settings.ProxyPort != int(port) {
		t.Fatalf("the new port was lost: saved %d, in use %d, %v", st.Settings.ProxyPort, s.state.Settings.ProxyPort, err)
	}
}

// Going back can fail, and Xray then restores what ran before the change: the tunnel. It has
// to come down all the same.
func TestATrialComesDownEvenWhenGoingBackFails(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	id := try(t, s, longTrial)
	if err := os.WriteFile(filepath.Join(s.dir, "active.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := endTrial(s, id, false); err != nil {
		t.Fatal(err)
	}
	if s.xray.Running() {
		t.Fatal("Xray still runs what was on trial")
	}
	if st := s.status(); st.LastError == "" || st.TunRunning || st.ProxyRunning {
		t.Fatalf("status = %v: it should say that nothing runs, and why", st)
	}
}

func TestATrialThatCantStartChangesNothing(t *testing.T) {
	s := newTestServer(t)
	port, release := busyPort(t)
	defer release()
	s.state.Settings.ProxyPort = port
	s.StartIdle()
	if _, err := s.startTrial(context.Background(), longTrial); err == nil {
		t.Fatal("a trial started on a port that is taken")
	}
	if s.trial != nil || !s.idle.Load() || s.xray.Running() {
		t.Fatalf("trial=%v idle=%v running=%v after a trial that didn't start", s.trial, s.idle.Load(), s.xray.Running())
	}
}

func TestStartTunTrialRefusals(t *testing.T) {
	s := newTestServer(t)
	start := func(seconds uint32) error {
		_, err := s.StartTunTrial(context.Background(), &pb.StartTunTrialRequest{Seconds: seconds})
		return err
	}
	if err := start(20); reasonOf(err) != "ROOT_REQUIRED" {
		t.Fatalf("without root = %v, want ROOT_REQUIRED", err)
	}
	for _, seconds := range []uint32{0, minTrialSeconds - 1, maxTrialSeconds + 1} {
		if err := start(seconds); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%d seconds = %v, want InvalidArgument", seconds, err)
		}
	}
	if err := endTrial(s, "", true); reasonOf(err) != "TRIAL_OVER" {
		t.Fatalf("ending no trial = %v, want TRIAL_OVER", err)
	}
}

// started is a daemon that starts with a saved tunnel.
func started(t *testing.T, before func(*Server)) *Server {
	t.Helper()
	old := mayTunnel
	mayTunnel = func(identity.Identity) bool { return true }
	t.Cleanup(func() { mayTunnel = old })
	s := newTestServer(t)
	s.state.Settings.Power, s.state.Settings.Tun = true, true
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(s)
	}
	boot(t.Context(), t, s, s.dir)
	return s
}

func command(t *testing.T, seconds int) (*startrequest.Held, func(*Server)) {
	t.Helper()
	h := new(startrequest.Held)
	return h, func(s *Server) {
		held, err := startrequest.Hold(s.dir, os.Getuid(), startrequest.Request{ID: "cmd", Seconds: seconds})
		if err != nil {
			t.Fatal(err)
		}
		*h = *held
		t.Cleanup(h.Release)
	}
}

func TestACommandStartsTheSavedTunnelOnTrial(t *testing.T) {
	_, ask := command(t, 30)
	s := started(t, ask)
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, true, false) // a crash or a reboot now leaves the tunnel off
	if left := time.Until(time.UnixMilli(s.status().TunTrialEndsAtMs)); left < 20*time.Second || left > 30*time.Second {
		t.Fatalf("the trial ends in %s, want 30s", left)
	}
	if err := endTrial(s, "cmd", true); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, true, true, true)
	wantSaved(t, s, true, true)
}

func TestACommandsTrialGoesBackToProxyMode(t *testing.T) {
	_, ask := command(t, 30)
	s := started(t, ask)
	if err := endTrial(s, "cmd", false); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, true, true, false)
	wantSaved(t, s, true, false)
}

// Whoever confirms may be gone, so the daemon ends the trial by its own clock.
func TestACommandsTrialEndsByItself(t *testing.T) {
	h, ask := command(t, 1) // shorter than any command may ask for
	s := started(t, ask)
	h.Release()
	s.mu.Lock()
	if left := time.Until(s.trial.ends); left > minTrialSeconds*time.Second || left < time.Second {
		t.Errorf("the trial ends in %s, want at most %ds", left, minTrialSeconds)
	}
	trial := s.trial
	s.mu.Unlock()
	s.trialExpired(trial)
	wantRuns(t, s, true, true, false)
	wantSaved(t, s, true, false)
}

// A daemon that comes back during a trial, while the command still waits, has no tunnel.
func TestACrashDuringACommandsTrialLeavesTheTunnelOff(t *testing.T) {
	_, ask := command(t, 30)
	s := started(t, ask)
	next := newTestServer(t)
	s.BeginShutdown()
	boot(t.Context(), t, next, s.dir)
	wantRuns(t, next, true, true, false)
	if next.status().TunTrialEndsAtMs != 0 {
		t.Fatal("the next daemon tries the tunnel again")
	}
}

func TestABootWithNobodyThereIsNoTrial(t *testing.T) {
	h, ask := command(t, 30)
	for name, before := range map[string]func(*Server){
		"no request": nil,
		"a dead command's file": func(s *Server) {
			raw := []byte(`{"id":"cmd","seconds":30}`)
			if err := os.WriteFile(startrequest.Path(s.dir), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := started(t, before)
			wantRuns(t, s, true, true, true)
			wantSaved(t, s, true, true)
			if s.status().TunTrialEndsAtMs != 0 {
				t.Fatal("a boot is on trial")
			}
		})
	}
	// Nothing to try: the command changes nothing.
	t.Run("idle", func(t *testing.T) {
		s := started(t, func(s *Server) { ask(s); s.StartIdle() })
		wantSaved(t, s, true, true)
		if s.trial != nil {
			t.Fatal("an idle daemon tries the tunnel")
		}
	})
	h.Release()
}

func TestATunnelThatCannotBeTriedSafelyStaysOff(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("needs a directory that can't be written to")
	}
	_, ask := command(t, 30)
	s := started(t, func(s *Server) {
		ask(s)
		// What Boot itself writes first.
		if err := os.MkdirAll(filepath.Join(s.dir, "subscriptions"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(s.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(s.dir, 0o700) })
	})
	if s.trial != nil || s.state.Settings.Tun {
		t.Fatal("the tunnel comes up without a way back")
	}
}

// A setup changes what the person is judging, so it waits. Nothing is downloaded or changed
// for it, and the trial goes on.
func TestNoSetupIsAppliedDuringATrial(t *testing.T) {
	p := newProvider(t)
	for name, keep := range map[string]bool{"kept": true, "not kept": false} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			doc := setupDoc(t, p)
			id := try(t, s, longTrial)
			before, asked := everything(t, s), p.requests()
			if _, err := tryApply(s, doc); reasonOf(err) != "TUNNEL_ON_TRIAL" || status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("apply = %v, want TUNNEL_ON_TRIAL", err)
			}
			if p.requests() != asked {
				t.Error("it downloaded something first")
			}
			if len(apply(t, s, doc, dryRun).Changes) == 0 {
				t.Error("a dry run changes nothing, and should say what it would")
			}
			same(t, before, everything(t, s))
			wantRuns(t, s, true, true, true)
			if err := endTrial(s, id, keep); err != nil {
				t.Fatal(err)
			}
			apply(t, s, doc)
			wantSaved(t, s, keep, keep)
		})
	}
}

// A trial that begins while a setup downloads what it needs stops the setup.
func TestATrialThatBeginsDuringADownload(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	doc := setupDoc(t, p)
	id, tried := "", sync.Once{}
	p.asking = func() { tried.Do(func() { id = try(t, s, longTrial) }) }
	if _, err := tryApply(s, doc); reasonOf(err) != "TUNNEL_ON_TRIAL" {
		t.Fatalf("apply = %v, want TUNNEL_ON_TRIAL", err)
	}
	if n := len(subscriptions(t, s)); n != 0 {
		t.Errorf("%d subscriptions were saved", n)
	}
	wantSaved(t, s, false, false)
	if err := endTrial(s, id, false); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, s, false, false, false)
}

// A setup that is in place when a trial begins outlives it.
func TestATrialThatEndsKeepsTheSetup(t *testing.T) {
	p := newProvider(t)
	s := newTestServer(t)
	doc := setupDoc(t, p)
	apply(t, s, doc)
	before := everything(t, s)
	if err := endTrial(s, try(t, s, longTrial), false); err != nil {
		t.Fatal(err)
	}
	same(t, before, everything(t, s))
	if res := apply(t, s, doc); len(res.Changes) != 0 {
		t.Errorf("the trial took something back:\n%s", lines(res.Changes))
	}
}

// However a change is saved, the trial isn't in it.
func TestASaveHookNeverSeesTheTrial(t *testing.T) {
	s := newTestServer(t)
	try(t, s, longTrial)
	err := s.changeWith(t.Context(), "", func(st *store.State) error { st.Settings.AllowLAN = true; return nil }, changeHooks{
		save: func(prev, next store.State) error {
			if prev.Settings.Power || prev.Settings.Tun || next.Settings.Power || next.Settings.Tun || !next.Settings.AllowLAN {
				t.Errorf("saved %+v after %+v", next.Settings, prev.Settings)
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
}

// halfASetup leaves the files as a daemon does that died while it saved a setup.
func halfASetup(t *testing.T, dir string) {
	t.Helper()
	old, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	journal, _ := json.Marshal(map[string]any{"files": map[string]any{"settings.json": old, "inbounds.json": nil}})
	for name, data := range map[string][]byte{setupJournal: journal, "inbounds.json": []byte(`[{"tag":"half"}]`)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The undo has the tunnel as it was saved before, which is on. It mustn't come after the trial
// saved it as off, or the start after this one brings the tunnel up with nobody there.
func TestAnUndoneSetupDoesNotBringTheTunnelBack(t *testing.T) {
	_, ask := command(t, 30)
	s := started(t, func(s *Server) {
		halfASetup(t, s.dir)
		ask(s)
	})
	if s.status().TunTrialEndsAtMs == 0 {
		t.Fatal("no trial")
	}
	wantSaved(t, s, true, false)
}

// A setup that couldn't be undone when it failed is undone before anything else is saved, or
// the next start would put its older files over that.
func TestASaveComesAfterAnUndo(t *testing.T) {
	s := newTestServer(t)
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	id := try(t, s, longTrial)
	halfASetup(t, s.dir)
	if err := endTrial(s, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, setupJournal)); !os.IsNotExist(err) {
		t.Fatalf("the next start would undo the confirmed tunnel: %v", err)
	}
	wantSaved(t, s, true, true)
	if st, err := store.Load(s.dir); err != nil || len(st.Inbounds) != 0 {
		t.Errorf("half a setup is left: %v, %v", st.Inbounds, err)
	}
}
