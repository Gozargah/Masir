package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// stubRelease makes the daemon's GitHub check answer without a network. It serves the
// version in tag, answers 304 while the tag is unchanged and the caller sent it back, and
// counts the checks that reached GitHub.
func stubRelease(t *testing.T, calls *int, tag *string) {
	t.Helper()
	old := latestRelease
	latestRelease = func(_ context.Context, _ update.Clients, _ string, etag string, _ bool) (*update.Release, string, bool, error) {
		(*calls)++
		if etag != "" && etag == *tag {
			return nil, etag, true, nil
		}
		return &update.Release{Tag: *tag, URL: "https://example.test/release", Published: time.Now()}, *tag, false, nil
	}
	t.Cleanup(func() { latestRelease = old })
}

func TestUpdateCheckIsCachedForOneDaysAndForcedOnDemand(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	calls := 0
	tag := "v9.9.9"
	stubRelease(t, &calls, &tag)

	first, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || first.GetRelease().GetLatestVersion() != "v9.9.9" {
		t.Fatalf("first check: calls=%d release=%v", calls, first.GetRelease())
	}
	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("a cached check asked GitHub %d times", calls)
	}
	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("a forced check asked GitHub %d times", calls)
	}
}

// A UI that opens its panel wants an answer newer than a day, and says so. The daemon
// refreshes then, conditionally: an unchanged release is a 304 and only its check time
// moves. No client can make the daemon trust a release more than a day old.
func TestUpdateCheckHonoursTheCallersMaxAge(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	calls := 0
	tag := "v9.9.9"
	stubRelease(t, &calls, &tag)

	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{MaxAgeMs: (10 * time.Minute).Milliseconds()}); err != nil {
		t.Fatal(err)
	}
	checkedAt := s.upd.slot(store.UpdateChannelStable).release.CheckedAtMs
	if calls != 1 {
		t.Fatalf("the first check asked GitHub %d times", calls)
	}
	// Inside the ten minutes the caller accepts: no request at all.
	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{MaxAgeMs: (10 * time.Minute).Milliseconds()}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("a check inside the caller's max age asked GitHub %d times", calls)
	}
	// A caller that wants an answer fresher than the cache: asked, and unchanged, so the
	// release stays and only when it was confirmed moves.
	s.upd.slot(store.UpdateChannelStable).release.CheckedAtMs = time.Now().Add(-time.Minute).UnixMilli()
	stale := s.upd.slot(store.UpdateChannelStable).release.CheckedAtMs
	again, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{MaxAgeMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("a stale-by-request check asked GitHub %d times", calls)
	}
	if again.GetRelease().GetCheckedAtMs() <= stale || again.GetRelease().GetCheckedAtMs() < checkedAt {
		t.Error("a confirmed release must report when it was confirmed")
	}
	if again.GetRelease().GetLatestVersion() != "v9.9.9" || again.GetRelease().GetIgnoredVersion() != "" {
		t.Fatalf("a not-modified check changed the release: %v", again.GetRelease())
	}

	// Even a caller asking to accept a week-old answer gets a day, as documented.
	s.upd.slot(store.UpdateChannelStable).release.CheckedAtMs = time.Now().Add(-25 * time.Hour).UnixMilli()
	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{MaxAgeMs: (7 * 24 * time.Hour).Milliseconds()}); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("a week-long max age skipped the daily refresh: %d calls", calls)
	}
}

func TestIgnoringAnUpdateLastsUntilANewerRelease(t *testing.T) {
	was := Version
	Version = "0.1.0"
	t.Cleanup(func() { Version = was })
	s := newTestServer(t)
	s.upd = &updates{}
	calls := 0
	tag := "v9.9.9"
	stubRelease(t, &calls, &tag)
	res, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.GetRelease().GetAvailable() {
		t.Fatalf("release isn't available: %v", res.GetRelease())
	}

	ignored, err := s.IgnoreUpdate(context.Background(), &pb.IgnoreUpdateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ignored.GetRelease().GetIgnoredVersion() != "v9.9.9" {
		t.Fatalf("ignored version = %q", ignored.GetRelease().GetIgnoredVersion())
	}
	// The update remains available for the CLI; only the prompt is hidden.
	if !ignored.GetRelease().GetAvailable() {
		t.Fatal("ignoring made the update unavailable")
	}

	again, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if again.GetRelease().GetIgnoredVersion() != "v9.9.9" {
		t.Fatalf("a cached check cleared the ignore: %q", again.GetRelease().GetIgnoredVersion())
	}

	// A UI checking every few minutes must not bring an ignored prompt back: a fresh
	// check that finds the same release keeps it hidden.
	fresh, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.GetRelease().GetIgnoredVersion() != "v9.9.9" {
		t.Fatalf("a fresh check of the same release cleared the ignore: %q", fresh.GetRelease().GetIgnoredVersion())
	}

	// A newer release is news again.
	tag = "v9.9.10"
	newer, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if newer.GetRelease().GetIgnoredVersion() != "" {
		t.Fatalf("a newer release kept the old ignore: %q", newer.GetRelease().GetIgnoredVersion())
	}
	if !newer.GetRelease().GetAvailable() || newer.GetRelease().GetLatestVersion() != "v9.9.10" {
		t.Fatalf("newer release = %v", newer.GetRelease())
	}
}

func TestIgnoreNeedsAReleaseCheck(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	if _, err := s.IgnoreUpdate(context.Background(), &pb.IgnoreUpdateRequest{}); err == nil {
		t.Fatal("an ignore before any check was accepted")
	}
}

// The app asks each time its panel opens. An answer from the cache is no event at all, and
// a check that reached GitHub is one the release check itself records, with its source.
func TestCheckingForAnUpdateIsNotAnOperation(t *testing.T) {
	s := analyticsServer(t)
	s.upd = &updates{}
	calls, tag := 0, "v9.9.9"
	stubRelease(t, &calls, &tag)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("masir-client", "gui"))
	for range 3 {
		if _, err := s.UnaryInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: rpcMethodPrefix + "CheckUpdate"}, func(ctx context.Context, _ any) (any, error) {
			return s.CheckUpdate(ctx, &pb.CheckUpdateRequest{})
		}); err != nil {
			t.Fatal(err)
		}
	}
	counts := map[string]int{}
	for _, e := range recordedEvents(t, s) {
		counts[e.Event]++
		if strings.HasPrefix(e.Event, "release_check_") && e.Properties["source"] != "gui" {
			t.Errorf("%s lost its source: %v", e.Event, e.Properties["source"])
		}
		// CheckUpdate sends no operation events, so there is none to name as the parent.
		if parent, _ := e.Properties["parent_operation_id"].(string); parent != "" {
			t.Errorf("%s names a parent operation that was never reported: %s", e.Event, parent)
		}
	}
	if len(counts) != 3 || counts["release_check_started"] != 1 || counts["release_check_finished"] != 1 || counts["update_checked"] != 1 {
		t.Fatalf("events = %v", counts)
	}
}

func TestCheckUpdateReleaseFailureIsNotDaemonUnavailable(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	old := latestRelease
	latestRelease = func(context.Context, update.Clients, string, string, bool) (*update.Release, string, bool, error) {
		return nil, "", false, errors.New("release lookup failed")
	}
	t.Cleanup(func() { latestRelease = old })

	_, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{})
	if status.Code(err) != codes.Unknown || status.Convert(err).Message() != "release lookup failed" {
		t.Fatalf("release failure = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s.CheckUpdate(ctx, &pb.CheckUpdateRequest{})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("canceled check = %v", err)
	}
}

// A laptop that starts before its Wi-Fi is up must hear about a release within the hour,
// not the next day.
func TestAFailedAutomaticCheckIsRetriedOnTheNextTick(t *testing.T) {
	s, _ := geoServer(t, []string{"ir"}, []string{"google"})
	s.upd = &updates{}
	checks := make(chan struct{}, 100)
	calls := 0
	old := latestRelease
	latestRelease = func(context.Context, update.Clients, string, string, bool) (*update.Release, string, bool, error) {
		calls++
		checks <- struct{}{}
		if calls == 1 {
			return nil, "", false, errors.New("no network")
		}
		return &update.Release{Tag: "v9.9.9", Published: time.Now()}, "v9.9.9", false, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.maintainUpdatesEvery(ctx, 0, 10*time.Millisecond)
	}()
	defer func() {
		cancel()
		<-done
		latestRelease = old
	}()
	for i := range 2 {
		select {
		case <-checks:
		case <-time.After(5 * time.Second):
			t.Fatalf("%d checks, want a second one after the failure", i)
		}
	}
	select {
	case <-checks:
		t.Fatal("checked again although the last answer is fresh")
	case <-time.After(200 * time.Millisecond): // about twenty ticks
	}
}

func TestCLIAndGeoUpdateTasksCannotRunTogether(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	s.upd.installMu.Lock()
	defer s.upd.installMu.Unlock()
	called := false
	runner := update.NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	if _, err := runner.Start(s.wrapUpdate("masir", false, "test", func(context.Context, *update.Reporter) error {
		called = true
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job := runner.Snapshot()
		if update.Finished(job.State) {
			if job.State != pb.UpdateState_UPDATE_STATE_FAILED || job.Error == "" {
				t.Fatalf("%v", job)
			}
			if called {
				t.Fatal("ran a second installer while another update held the lock")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("second update did not reject concurrent installation")
}

func TestUpdateChannelsAreCachedIndependentlyAndFollowSavedSetting(t *testing.T) {
	was := Version
	Version = "0.1.0"
	t.Cleanup(func() { Version = was })

	s := newTestServer(t)
	s.upd = &updates{}
	old := latestRelease
	t.Cleanup(func() { latestRelease = old })

	var stableCalls, betaCalls int
	var seenETags []string
	latestRelease = func(_ context.Context, _ update.Clients, _ string, etag string, pre bool) (*update.Release, string, bool, error) {
		seenETags = append(seenETags, etag)
		if pre {
			betaCalls++
			if etag == "etag-beta" {
				return nil, etag, true, nil
			}
			return &update.Release{Tag: "v0.2.0-beta.1", Prerelease: true, Published: time.Now()}, "etag-beta", false, nil
		}
		stableCalls++
		if etag == "etag-stable" {
			return nil, etag, true, nil
		}
		return &update.Release{Tag: "v0.1.14", Published: time.Now()}, "etag-stable", false, nil
	}

	// Default saved channel is stable.
	st := statusOf(t, s)
	if st.GetSettings().GetUpdateChannel() != pb.UpdateChannel_UPDATE_CHANNEL_STABLE {
		t.Fatalf("default update channel = %v, want STABLE", st.GetSettings().GetUpdateChannel())
	}

	stableRes, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if stableRes.GetRelease().GetLatestVersion() != "v0.1.14" || stableRes.GetRelease().GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_STABLE {
		t.Fatalf("stable check = %+v", stableRes.GetRelease())
	}

	// One-shot beta check must use its own cache/ETag and must NOT leak into Status.LatestRelease.
	betaRes, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{Channel: pb.UpdateChannel_UPDATE_CHANNEL_BETA})
	if err != nil {
		t.Fatal(err)
	}
	if betaRes.GetRelease().GetLatestVersion() != "v0.2.0-beta.1" || betaRes.GetRelease().GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		t.Fatalf("beta check = %+v", betaRes.GetRelease())
	}
	if got := statusOf(t, s).GetLatestRelease().GetLatestVersion(); got != "v0.1.14" {
		t.Fatalf("status LatestRelease after one-shot beta check = %q, want v0.1.14", got)
	}
	if stableCalls != 1 || betaCalls != 1 || seenETags[1] != "" {
		t.Fatalf("stableCalls=%d betaCalls=%d etags=%v", stableCalls, betaCalls, seenETags)
	}

	ignored, err := s.IgnoreUpdate(t.Context(), &pb.IgnoreUpdateRequest{Channel: pb.UpdateChannel_UPDATE_CHANNEL_BETA})
	if err != nil || ignored.GetRelease().GetIgnoredVersion() != "v0.2.0-beta.1" || statusOf(t, s).GetLatestRelease().GetIgnoredVersion() != "" {
		t.Fatalf("one-shot ignore leaked: %v %v", ignored, err)
	}
	// Switching saved channel to BETA flips Status.LatestRelease to beta's cached slot.
	chBeta := pb.UpdateChannel_UPDATE_CHANNEL_BETA
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{UpdateChannel: &chBeta}); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t, s)
	if st.GetSettings().GetUpdateChannel() != pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		t.Fatalf("saved channel = %v, want BETA", st.GetSettings().GetUpdateChannel())
	}
	if got := st.GetLatestRelease().GetLatestVersion(); got != "v0.2.0-beta.1" {
		t.Fatalf("status LatestRelease on beta = %q, want v0.2.0-beta.1", got)
	}

	// Forced beta check uses beta's ETag (304) without touching stable's cache.
	if _, err := s.CheckUpdate(context.Background(), &pb.CheckUpdateRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	if seenETags[len(seenETags)-1] != "etag-beta" {
		t.Fatalf("forced beta check sent etag %q, want etag-beta", seenETags[len(seenETags)-1])
	}

	// Switching back to STABLE restores stable's cached release.
	chStable := pb.UpdateChannel_UPDATE_CHANNEL_STABLE
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{UpdateChannel: &chStable}); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, s).GetLatestRelease().GetLatestVersion(); got != "v0.1.14" {
		t.Fatalf("status LatestRelease back on stable = %q, want v0.1.14", got)
	}

	// Invalid or unspecified channel in UpdateSettings is rejected.
	bad := pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{UpdateChannel: &bad}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unspecified UpdateSettings = %v, want InvalidArgument", err)
	}
	unknown := pb.UpdateChannel(99)
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{UpdateChannel: &unknown}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown UpdateSettings = %v, want InvalidArgument", err)
	}
}

// A program replaced inside a container is the old one again when the container is
// recreated, with the data that the new one wrote.
func TestAContainerRefusesToReplaceTheProgram(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{masir: &update.Runner{}, geo: &update.Runner{}}
	old := contained
	t.Cleanup(func() { contained = old })
	contained = func() bool { return true }
	_, err := s.StartUpdate(context.Background(), &pb.StartUpdateRequest{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "image") {
		t.Fatalf("got %v, want a refusal that names the image", err)
	}
}
