package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type controlResult struct {
	job *pb.UpdateJob
	err error
}

func waitRequest(t *testing.T, r *Runner, want requestKind) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		got := r.request
		r.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("runner never recorded request %v", want)
}

func TestStopDuringGeoPreflightPreventsInstalling(t *testing.T) {
	gh := newFakeGitHub(t)
	geosite, geoip := []byte("new site"), []byte("new ip")
	gh.publish(GeoRepo, "20261024", map[string][]byte{
		"geosite.dat": geosite, "geosite.dat.sha256sum": []byte(sum(geosite) + "  geosite.dat"),
		"geoip.dat": geoip, "geoip.dat.sha256sum": []byte(sum(geoip) + "  geoip.dat"),
	})
	assets := t.TempDir()
	for name, body := range map[string]string{"geosite.dat": "old site", "geoip.dat": "old ip"} {
		if err := os.WriteFile(filepath.Join(assets, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	preflightStarted := make(chan struct{})
	release := make(chan struct{})
	reloaded := false
	var once sync.Once
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	task := Geo{
		Clients: clients(), AssetDir: assets, WorkDir: r.workDir,
		Preflight: func(string, string) []*pb.RuleProblem {
			once.Do(func() { close(preflightStarted) })
			<-release
			return nil
		},
		Reload: func() error { reloaded = true; return nil },
	}
	if _, err := r.Start(task.Run); err != nil {
		t.Fatal(err)
	}
	<-preflightStarted
	stopCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Stop()
		stopCh <- controlResult{job, err}
	}()
	waitRequest(t, r, requestStop)
	close(release)
	res := <-stopCh
	if res.err != nil || res.job.GetState() != pb.UpdateState_UPDATE_STATE_STOPPED {
		t.Fatalf("stop = %v, %v; want STOPPED", res.job.GetState(), res.err)
	}
	if reloaded {
		t.Fatal("Xray was reloaded after the stop was accepted")
	}
	for name, want := range map[string]string{"geosite.dat": "old site", "geoip.dat": "old ip"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want old data", name, got, err)
		}
	}
	if r.Active() {
		t.Fatal("stopped job retained its reservation")
	}
	for _, suffix := range []string{".old", ".new"} {
		for _, name := range []string{"geosite.dat", "geoip.dat"} {
			if _, err := os.Stat(filepath.Join(assets, name+suffix)); !os.IsNotExist(err) {
				t.Fatalf("stop left %s%s: %v", name, suffix, err)
			}
		}
	}
}

func TestPauseAcceptedDuringDownloadPreventsLaterInstall(t *testing.T) {
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	started := make(chan struct{})
	cancelled := make(chan struct{})
	allow := make(chan struct{})
	installed := false
	var mu sync.Mutex
	task := func(ctx context.Context, rep *Reporter) error {
		rep.State(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-allow
		if err := rep.BeginInstall(); err == nil {
			mu.Lock()
			installed = true
			mu.Unlock()
			rep.State(pb.UpdateState_UPDATE_STATE_DONE)
		}
		return ctx.Err()
	}
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	<-started
	pauseCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Pause()
		pauseCh <- controlResult{job, err}
	}()
	<-cancelled
	waitRequest(t, r, requestPause)
	close(allow)
	res := <-pauseCh
	if res.err != nil || res.job.GetState() != pb.UpdateState_UPDATE_STATE_PAUSED {
		t.Fatalf("pause = %v, %v; want PAUSED", res.job.GetState(), res.err)
	}
	mu.Lock()
	didInstall := installed
	mu.Unlock()
	if didInstall {
		t.Fatal("BeginInstall succeeded after Pause was accepted")
	}
	// Stopping the paused job cleans its work directory and releases the reservation.
	stopJob, err := r.Stop()
	if err != nil || stopJob.GetState() != pb.UpdateState_UPDATE_STATE_STOPPED {
		t.Fatalf("stop paused = %v, %v", stopJob.GetState(), err)
	}
	if r.Active() {
		t.Fatal("stopped paused job retained its reservation")
	}
}

func TestStopConcurrentWithPauseSupersedesPause(t *testing.T) {
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	started := make(chan struct{})
	ctxDone := make(chan struct{})
	release := make(chan struct{})
	task := func(ctx context.Context, rep *Reporter) error {
		rep.State(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
		close(started)
		<-ctx.Done()
		close(ctxDone)
		<-release
		return ctx.Err()
	}
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	<-started
	pauseCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Pause()
		pauseCh <- controlResult{job, err}
	}()
	<-ctxDone
	waitRequest(t, r, requestPause)
	stopCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Stop()
		stopCh <- controlResult{job, err}
	}()
	waitRequest(t, r, requestStop)
	close(release)
	pres := <-pauseCh
	sres := <-stopCh
	if sres.err != nil || sres.job.GetState() != pb.UpdateState_UPDATE_STATE_STOPPED {
		t.Fatalf("stop = %v, %v; want STOPPED", sres.job.GetState(), sres.err)
	}
	if pres.err == nil {
		t.Fatalf("pause returned nil after Stop superseded it: %v", pres.job.GetState())
	}
	if r.Active() {
		t.Fatal("stopped job retained its reservation")
	}
	if _, err := os.Stat(r.workDir); !os.IsNotExist(err) {
		t.Fatalf("stopped job did not delete workDir: %v", err)
	}
}

func TestPauseAfterStopPendingIsRejected(t *testing.T) {
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	started := make(chan struct{})
	ctxDone := make(chan struct{})
	release := make(chan struct{})
	task := func(ctx context.Context, rep *Reporter) error {
		rep.State(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
		close(started)
		<-ctx.Done()
		close(ctxDone)
		<-release
		return ctx.Err()
	}
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	<-started
	stopCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Stop()
		stopCh <- controlResult{job, err}
	}()
	<-ctxDone
	waitRequest(t, r, requestStop)
	if job, err := r.Pause(); err == nil {
		t.Fatalf("Pause succeeded while Stop was pending: %v", job.GetState())
	}
	close(release)
	sres := <-stopCh
	if sres.err != nil || sres.job.GetState() != pb.UpdateState_UPDATE_STATE_STOPPED {
		t.Fatalf("stop = %v, %v", sres.job.GetState(), sres.err)
	}
}

func TestStopAfterTerminalPublicationDoesNotReportStopped(t *testing.T) {
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	published := make(chan struct{})
	release := make(chan struct{})
	task := func(ctx context.Context, rep *Reporter) error {
		rep.State(pb.UpdateState_UPDATE_STATE_DONE)
		close(published)
		<-release
		return nil
	}
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	<-published
	stopCh := make(chan controlResult, 1)
	go func() {
		job, err := r.Stop()
		stopCh <- controlResult{job, err}
	}()
	var res controlResult
	select {
	case res = <-stopCh:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop blocked on a job that already published DONE")
	}
	if res.err == nil {
		t.Fatalf("Stop returned %v with nil error after DONE", res.job.GetState())
	}
	close(release)
	if job := wait(t, r); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("final state = %v, want DONE", job.State)
	}
}

func TestStopCannotInterruptInstallOrOverrideSuccess(t *testing.T) {
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	inInstall := make(chan struct{})
	release := make(chan struct{})
	task := func(ctx context.Context, rep *Reporter) error {
		if err := rep.BeginInstall(); err != nil {
			return err
		}
		close(inInstall)
		<-release
		rep.State(pb.UpdateState_UPDATE_STATE_DONE)
		return nil
	}
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	<-inInstall
	if _, err := r.Stop(); !errors.Is(err, ErrCritical) {
		t.Fatalf("Stop during install = %v, want ErrCritical", err)
	}
	if _, err := r.Pause(); !errors.Is(err, ErrCritical) {
		t.Fatalf("Pause during install = %v, want ErrCritical", err)
	}
	close(release)
	if job := wait(t, r); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("final state = %v, want DONE", job.State)
	}
}
