package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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
	if s.xray.Running() {
		t.Fatal("the trial went back to a tunnel")
	}
	s.mu.Lock()
	s.lastErr = "something"
	s.retryLocked(context.Background())
	s.mu.Unlock()
	if s.xray.Running() {
		t.Fatal("a retry brought the tunnel back")
	}
	wantSaved(t, s, true, true)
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
