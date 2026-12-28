package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFailedAlwaysOnRequestRestoresIdleBeforeConcurrentOn(t *testing.T) {
	old := handoverWait
	handoverWait = 300 * time.Millisecond
	t.Cleanup(func() { handoverWait = old })

	s := newTestServer(t)
	s.StartIdle()
	s.heldPorts.Store(true)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := uint32(busy.Addr().(*net.TCPAddr).Port)
	on := true

	bDone := make(chan error, 1)
	go func() {
		_, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{
			AlwaysOnProxy: &on, ProxyPort: &port,
		})
		bDone <- err
	}()
	// Let B enter the handover wait while holding the state lock.
	time.Sleep(80 * time.Millisecond)

	aDone := make(chan error, 1)
	go func() {
		_, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{
			AlwaysOnProxy: &on,
		})
		aDone <- err
	}()
	select {
	case aErr := <-aDone:
		if aErr != nil {
			t.Fatalf("valid request failed: %v", aErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("valid request blocked behind failed request")
	}
	bErr := <-bDone
	if bErr == nil {
		t.Fatal("busy-port request unexpectedly succeeded")
	}
	if s.Idle() {
		t.Fatal("successful AlwaysOnProxy=true left daemon idle")
	}
	if !s.xray.Running() {
		t.Fatal("successful AlwaysOnProxy=true did not start xray")
	}
	saved, err := store.Load(s.dir)
	if err != nil || !saved.Settings.AlwaysOnProxy {
		t.Fatalf("saved settings = %+v, %v", saved.Settings, err)
	}
}

func TestFailedSaveRollbackRestoresIdleBeforeRollback(t *testing.T) {
	s := newTestServer(t)
	s.StartIdle()
	s.mu.Lock()
	s.state.Settings.Power = true
	s.state.Settings.AlwaysOnProxy = false
	s.mu.Unlock()
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	// Make the settings save fail after apply has started Xray.
	settingsPath := filepath.Join(s.dir, "settings.json")
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(settingsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	on := true
	_, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{AlwaysOnProxy: &on})
	if status.Code(err) != codes.Internal {
		t.Fatalf("save failure error = %v, want Internal", err)
	}
	if !s.Idle() {
		t.Fatal("failed save did not restore idle before rollback")
	}
	if s.xray.Running() {
		t.Fatal("idle daemon left Xray running after failed save rollback")
	}
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	if !st.Settings.Power || st.Settings.AlwaysOnProxy {
		t.Fatalf("in-memory state changed after failed save: %+v", st.Settings)
	}
}

func TestFailedSaveAbortsChangeHookOnce(t *testing.T) {
	s := newTestServer(t)
	if err := store.Save(s.dir, s.state); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(s.dir, "settings.json")
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(settingsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	begins, aborts := 0, 0
	err := s.changeWith(context.Background(), "save failure", func(st *store.State) error {
		st.Settings.Power = true
		return nil
	}, changeHooks{
		begin: func() { begins++ },
		abort: func() { aborts++ },
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("change error = %v, want Internal", err)
	}
	if begins != 1 || aborts != 1 {
		t.Fatalf("hooks begin=%d abort=%d, want 1/1", begins, aborts)
	}
}

func TestGeoUpdateHoldsXrayMuGuard(t *testing.T) {
	s := newTestServer(t)
	g := s.geoUpdate(update.Clients{}, false, false)
	if g.LockXray == nil {
		t.Fatal("geo update has no Xray guard")
	}
	s.xrayMu.Lock()
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- g.LockXray(func() error {
			close(entered)
			return nil
		})
	}()
	select {
	case <-entered:
		s.xrayMu.Unlock()
		t.Fatal("geo guard ran while xrayMu was held")
	case <-time.After(100 * time.Millisecond):
	}
	s.xrayMu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("geo guard did not run after xrayMu was released")
	}
}

func TestFailedSettingsValidationRestoresIdle(t *testing.T) {
	s := newTestServer(t)
	s.StartIdle()
	on := true
	badPort := uint32(0)
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{
		AlwaysOnProxy: &on, ProxyPort: &badPort,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad settings error = %v, want InvalidArgument", err)
	}
	if !s.Idle() {
		t.Fatal("failed validation cleared idle")
	}
	onPower(t, s)
	if s.Idle() {
		t.Fatal("power on did not end idle")
	}
}

func onPower(t *testing.T, s *Server) {
	t.Helper()
	if _, err := s.SetPower(context.Background(), &pb.SetPowerRequest{On: true}); err != nil {
		t.Fatal(err)
	}
}

func TestChangeHooksHoldStateLock(t *testing.T) {
	s := newTestServer(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.changeWith(context.Background(), "hooked", func(*store.State) error { return nil }, changeHooks{
			commit: func(store.State) {
				close(entered)
				<-release
			},
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("commit hook did not run")
	}
	secondEntered := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- s.changeWith(context.Background(), "second", func(*store.State) error { return nil }, changeHooks{
			begin: func() { close(secondEntered) },
		})
	}()
	select {
	case <-secondEntered:
		t.Fatal("second change entered while commit hook held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("second change did not run after the commit hook released")
	}
}

func TestUpdateSettingsIntervalMatchesSavedState(t *testing.T) {
	s := newTestServer(t)
	minutes := uint32(90)
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{SubIntervalMinutes: &minutes}); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load(s.dir)
	if err != nil || saved.Settings.SubIntervalMinutes != 90 {
		t.Fatalf("saved settings = %+v, %v", saved.Settings, err)
	}
	if got := s.subs.Interval(&subs.Subscription{}); got != 90*time.Minute {
		t.Fatalf("subscription interval = %v, want 90m", got)
	}
}

func TestSaveFailureRollbackFailureIsReportedAndReconciled(t *testing.T) {
	s, geoDir := geoServer(t, []string{"ir"}, []string{"google"})
	st := store.State{Settings: store.DefaultSettings()}
	st.Rules = []store.Rule{{
		Tag:    "broken",
		Match:  []byte(`{"ip":["geoip:in-ir"]}`),
		Target: store.Target{Kind: store.TargetDirect},
	}}
	st.Settings.Power = true
	st.Settings.AlwaysOnProxy = false
	st.Settings.ProxyPort = freePort(t)
	st.Settings.AllowLAN = false
	if err := store.Save(s.dir, st); err != nil {
		t.Fatal(err)
	}
	// Make SaveDiff fail when the changed routing file is written.
	if err := os.Remove(filepath.Join(s.dir, "routing.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.dir, "routing.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
	before := s.changes.revision.Load()

	ctx := context.Background()
	err := s.change(ctx, "disable broken", func(next *store.State) error {
		return next.SetRuleEnabled("broken", false, "test")
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("change error = %v, want Internal save failure", err)
	}
	if !s.xray.Running() {
		t.Fatal("failed rollback should leave the newly applied runtime running")
	}
	s.mu.Lock()
	lastErr := s.lastErr
	stateDisabled := len(s.state.Rules) == 1 && s.state.Rules[0].Disabled
	s.mu.Unlock()
	if lastErr == "" {
		t.Fatal("failed rollback did not record lastErr")
	}
	if stateDisabled {
		t.Fatal("failed save reached in-memory state")
	}
	if s.changes.revision.Load() <= before {
		t.Fatal("failed rollback did not notify status watchers")
	}
	if st := statusOf(t, s); st.LastError == "" {
		t.Fatal("status did not report failed rollback")
	}

	// The retry path can now reconcile the saved state once the geo data builds it.
	writeGeo(t, geoDir, []string{"ir", "in-ir"}, []string{"google"})
	s.mu.Lock()
	err = s.reconcileLocked(ctx)
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("reconcile saved state: %v", err)
	}
	if st := statusOf(t, s); st.LastError != "" || !st.ProxyRunning {
		t.Fatalf("status after reconcile = %+v", st)
	}
}

func TestSelectConfigReportsRollbackApplyFailureAndRetries(t *testing.T) {
	s := newTestServer(t)
	subID, cfgs := addSub(t, s, "Main", "Other")
	ctx := context.Background()
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Main"]}); err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := busy.Addr().(*net.TCPAddr).Port
	s.mu.Lock()
	s.state.Settings.Power = true
	s.state.Settings.ProxyPort = port
	s.mu.Unlock()
	before := s.changes.revision.Load()

	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Other"]}); err == nil {
		t.Fatal("selection with a busy proxy port unexpectedly succeeded")
	}
	active, err := s.subs.Active()
	if err != nil || active.ConfigID != cfgs["Main"] {
		t.Fatalf("active selection after failed restore = %+v, %v; want Main", active, err)
	}
	s.mu.Lock()
	lastErr := s.lastErr
	s.mu.Unlock()
	if lastErr == "" {
		t.Fatal("failed rollback apply was silently dropped")
	}
	if s.changes.revision.Load() <= before {
		t.Fatal("rollback failure did not notify status watchers")
	}
	if st := statusOf(t, s); st.LastError == "" {
		t.Fatal("status did not report rollback apply failure")
	}
	busy.Close()
	s.mu.Lock()
	err = s.reconcileLocked(ctx)
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("reconcile after rollback failure: %v", err)
	}
	if st := statusOf(t, s); st.LastError != "" || !st.ProxyRunning {
		t.Fatalf("status after retry = %+v", st)
	}
}

// damageSelection selects a server, turns masir on and corrupts the saved selection.
func damageSelection(t *testing.T) (s *Server, subID string, cfgs map[string]string) {
	t.Helper()
	s = newTestServer(t)
	subID, cfgs = addSub(t, s, "Main", "Other")
	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Main"]}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "active.json"), []byte(`{"subscriptionId":`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.state.Settings.Power = true
	s.mu.Unlock()
	return s, subID, cfgs
}

func TestSelectConfigRepairsADamagedSelection(t *testing.T) {
	s, subID, cfgs := damageSelection(t)
	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Other"]}); err != nil {
		t.Fatalf("select a server over a damaged selection: %v", err)
	}
	if a, err := s.subs.Active(); err != nil || a.ConfigID != cfgs["Other"] {
		t.Fatalf("selection = %+v, %v; want Other", a, err)
	}
	if bad, err := os.ReadFile(filepath.Join(s.dir, "active.json.bad")); err != nil || string(bad) != `{"subscriptionId":` {
		t.Fatalf("damaged file kept aside = %q, %v", bad, err)
	}
	if st := statusOf(t, s); !st.ProxyRunning || st.LastError != "" {
		t.Fatalf("status = %+v", st)
	}
}

// Rolling back to no selection would send the proxy's traffic out directly.
func TestFailedApplyOverADamagedSelectionKeepsTheNewOne(t *testing.T) {
	s, subID, cfgs := damageSelection(t)
	port, release := busyPort(t)
	s.mu.Lock()
	s.state.Settings.ProxyPort = port
	s.mu.Unlock()
	ctx := context.Background()
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Other"]}); err == nil {
		t.Fatal("selection with a busy proxy port unexpectedly succeeded")
	}
	if a, err := s.subs.Active(); err != nil || a.ConfigID != cfgs["Other"] {
		t.Fatalf("selection = %+v, %v; want Other", a, err)
	}
	if st := statusOf(t, s); st.LastError == "" {
		t.Fatal("status did not report the failed apply")
	}
	release()
	s.mu.Lock()
	err := s.reconcileLocked(ctx)
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestExpectedXrayApplyErrorsAreOperational(t *testing.T) {
	for _, err := range []error{
		errors.New("listen tcp 127.0.0.1:7890: bind: address already in use"),
		errors.New("failed to add system route"),
		errors.New("wintun: driver unavailable"),
	} {
		if xrayApplyUnexpected(err) {
			t.Errorf("%v classified unexpected", err)
		}
	}
	if !xrayApplyUnexpected(errors.New("something exploded unexpectedly")) {
		t.Error("unexpected core failure classified expected")
	}
}

func TestPortConflictApplyEventOmitsErrorMessage(t *testing.T) {
	s := analyticsServer(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := uint32(busy.Addr().(*net.TCPAddr).Port)
	on := true
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{AlwaysOnProxy: &on, ProxyPort: &port}); err == nil {
		t.Fatal("busy port unexpectedly succeeded")
	}
	found := false
	for _, e := range recordedEvents(t, s) {
		if e.Event != "xray_apply_failed" {
			continue
		}
		found = true
		if _, ok := e.Properties["error_message"]; ok {
			t.Fatal("expected port conflict retained error_message")
		}
	}
	if !found {
		t.Fatal("missing xray_apply_failed event")
	}
}

func TestGateFailureNotifiesStatusWatchers(t *testing.T) {
	s, geoDir := geoServer(t, []string{"ir"}, []string{"google"})
	addRule(t, s, "iran", `{"ip":["geoip:ir"]}`, "direct")
	writeGeo(t, geoDir, []string{"de"}, []string{"google"})

	ch, unsubscribe := s.changes.subscribe()
	defer unsubscribe()
	if _, err := s.SetPower(context.Background(), &pb.SetPowerRequest{On: true}); err == nil {
		t.Fatal("start with broken rule unexpectedly succeeded")
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("gate failure did not notify status watchers")
	}
	if st := statusOf(t, s); len(st.RuleProblems) != 1 || st.RuleProblems[0].RuleTag != "iran" {
		t.Fatalf("status rule problems = %+v", st.RuleProblems)
	}
}

func TestBeginShutdownCancelsUnnamedLatencyProbe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	s := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{}, 1)
	go func() {
		_, _ = s.TestLatency(ctx, &pb.TestLatencyRequest{
			XrayConfigJson: `{"outbounds":[{"protocol":"freedom"}]}`,
			ProbeUrl:       "http://" + ln.Addr().String() + "/",
		})
		done <- struct{}{}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.testMu.Lock()
		active := len(s.probes)
		s.testMu.Unlock()
		if active > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unnamed latency probe did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.BeginShutdown()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("unnamed latency probe still running after BeginShutdown")
	}
	s.testMu.Lock()
	left := len(s.probes) + len(s.tests)
	s.testMu.Unlock()
	if left != 0 {
		t.Fatalf("%d latency probes still tracked after shutdown", left)
	}
}

type testSubscriptionLatencyStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *testSubscriptionLatencyStream) Context() context.Context {
	return s.ctx
}

func (s *testSubscriptionLatencyStream) Send(*pb.TestSubscriptionLatencyResponse) error {
	return nil
}

func TestBeginShutdownCancelsSubscriptionLatency(t *testing.T) {
	blackhole, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := blackhole.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		blackhole.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	body := fmt.Sprintf(`[{"tag":"slow","protocol":"trojan","settings":{"servers":[{"address":"127.0.0.1","port":%d,"password":"x"}]},"streamSettings":{"security":"tls"}}]`, blackhole.Addr().(*net.TCPAddr).Port)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer provider.Close()
	s := newTestServer(t)
	added, err := s.AddSubscription(context.Background(), &pb.AddSubscriptionRequest{Url: provider.URL})
	if err != nil {
		t.Fatal(err)
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.TestSubscriptionLatency(&pb.TestSubscriptionLatencyRequest{SubscriptionId: added.Subscription.Id}, &testSubscriptionLatencyStream{ctx: streamCtx})
	}()
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	s.BeginShutdown()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("subscription latency stream still running after BeginShutdown")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("subscription latency stream took %v to end after BeginShutdown", took)
	}
}

func TestDesktopImportUploadDoesNotHoldUpdateLockAndEndsOnShutdown(t *testing.T) {
	s := newTestServer(t)
	s.initUpdates(t.TempDir())
	client := dialInProcess(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := client.ImportDesktopUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Let the handler enter Recv before checking the writer lock.
	time.Sleep(100 * time.Millisecond)
	if !s.upd.installMu.TryLock() {
		t.Fatal("desktop upload held the exclusive update lock before authentication")
	}
	s.upd.installMu.Unlock()

	shutdownDone := make(chan struct{})
	go func() {
		s.BeginShutdown()
		close(shutdownDone)
	}()
	select {
	case <-shutdownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("BeginShutdown blocked on a stalled desktop upload")
	}
	result := make(chan error, 1)
	go func() {
		_, err := stream.CloseAndRecv()
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("stalled desktop import succeeded after shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled desktop import did not end after shutdown")
	}
}

func TestBeginShutdownWaitsForActiveDesktopCommit(t *testing.T) {
	s := newTestServer(t)
	if !s.beginCommit() {
		t.Fatal("commit refused before shutdown")
	}
	done := make(chan struct{})
	go func() {
		s.BeginShutdown()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("BeginShutdown returned while a desktop commit was active")
	case <-time.After(200 * time.Millisecond):
	}
	if s.beginCommit() {
		s.endCommit()
		t.Fatal("accepted a new commit after shutdown began")
	}
	s.endCommit()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("BeginShutdown did not finish after the commit ended")
	}
}

func TestDesktopImportRejectsDeadlineBeyondFiveMinutes(t *testing.T) {
	s := newTestServer(t)
	s.initUpdates(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	stream, err := dialInProcess(t, s).ImportDesktopUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Send(&pb.ImportDesktopUpdateRequest{})
	if _, err := stream.CloseAndRecv(); err == nil {
		t.Fatal("deadline beyond five minutes accepted")
	}
}

func TestBootRecoversInterruptedGeoBeforeReconcile(t *testing.T) {
	geoDir := t.TempDir()
	for name, content := range map[string]string{
		"geoip.dat":       "partial-ip",
		"geosite.dat":     "partial-site",
		"geoip.dat.old":   "old-ip",
		"geosite.dat.old": "old-site",
	} {
		if err := os.WriteFile(filepath.Join(geoDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if err := store.Save(dir, store.State{Settings: store.DefaultSettings()}); err != nil {
		t.Fatal(err)
	}
	xc := xray.New(geoDir)
	t.Cleanup(func() { _ = xc.Close() })
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boot(ctx, t, s, dir)
	for name, want := range map[string]string{"geoip.dat": "old-ip", "geosite.dat": "old-site"} {
		got, err := os.ReadFile(filepath.Join(geoDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q restored before boot apply", name, got, err, want)
		}
	}
}
