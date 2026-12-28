package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func analyticsServer(t *testing.T) *Server {
	t.Helper()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"Ok"}`))
	}))
	t.Cleanup(endpoint.Close)
	t.Setenv("MASIR_POSTHOG_HOST", endpoint.URL)
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	s := newTestServer(t)
	if err := coreanalytics.MarkNoticeShown(s.dir); err != nil {
		t.Fatal(err)
	}
	s.analytics = analytics.New(analytics.Options{Dir: s.dir, Version: "0.1.3", Enabled: true})
	t.Cleanup(s.CloseAnalytics)
	return s
}
func recordedEvents(t *testing.T, s *Server) []struct {
	Event      string
	Properties map[string]any
} {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.dir, "analytics/outbox"))
	if err != nil {
		t.Fatal(err)
	}
	var events []struct {
		Event      string
		Properties map[string]any
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(s.dir, "analytics/outbox", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			Capture *struct {
				Event      string
				Properties map[string]any
			}
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		if record.Capture != nil {
			events = append(events, *record.Capture)
		}
	}
	return events
}
func TestOperationCorrelatesOutcomeAndSubsystemFailure(t *testing.T) {
	s := analyticsServer(t)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("masir-client", "gui"))
	_, err := s.UnaryInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: rpcMethodPrefix + "SetPower"}, func(ctx context.Context, _ any) (any, error) {
		s.trackError("xray_apply_failed", errors.New("address already in use"), operationProps(ctx, nil), false)
		return nil, status.Error(codes.Internal, "address already in use")
	})
	if err == nil {
		t.Fatal("operation unexpectedly succeeded")
	}
	counts := map[string]int{}
	id := ""
	for _, e := range recordedEvents(t, s) {
		counts[e.Event]++
		got, _ := e.Properties["operation_id"].(string)
		if got == "" || id != "" && got != id {
			t.Fatalf("correlation lost: %v", e)
		}
		id = got
		if e.Properties["source"] != "gui" {
			t.Fatal("lost client source")
		}
		if e.Event == "operation_finished" && e.Properties["outcome"] != "failure" {
			t.Fatal("incorrect outcome")
		}
	}
	for _, event := range []string{"operation_started", "operation_finished", "rpc_failed", "xray_apply_failed"} {
		if counts[event] != 1 {
			t.Fatalf("%s count=%d", event, counts[event])
		}
	}
}
func TestSuccessfulPollingDoesNotGenerateOperations(t *testing.T) {
	s := analyticsServer(t)
	for _, method := range []string{"GetStatus", "GetSettings", "ListSubscriptions", "TestLatency"} {
		_, _ = s.UnaryInterceptor()(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: rpcMethodPrefix + method}, func(context.Context, any) (any, error) { return nil, nil })
	}
	if _, err := os.Stat(filepath.Join(s.dir, "analytics/outbox")); !os.IsNotExist(err) {
		t.Fatal("successful reads generated telemetry")
	}
}
func TestRestartingUpdateIsNotFinishedSuccessfully(t *testing.T) {
	s := analyticsServer(t)
	s.initUpdates(s.dir)
	task := s.wrapUpdate("masir", false, "test", func(ctx context.Context, r *update.Reporter) error {
		r.State(pb.UpdateState_UPDATE_STATE_RESTARTING)
		return nil
	})
	if _, err := s.upd.masir.Start(task); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for s.upd.masir.Active() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	found := false
	for _, e := range recordedEvents(t, s) {
		if e.Event == "update_finished" {
			t.Fatal("restart incorrectly recorded as finished")
		}
		if e.Event == "update_applied" {
			found = true
			if _, ok := e.Properties["success"]; ok {
				t.Fatal("pending restart claimed success")
			}
		}
	}
	if !found {
		t.Fatal("missing pending-restart event")
	}
}

func TestCaptureEventRejectsNonObjectProperties(t *testing.T) {
	s := analyticsServer(t)
	ctx := context.Background()
	for _, raw := range []string{"null", "[]", `"text"`, "1", "true", "{"} {
		_, err := s.CaptureEvent(ctx, &pb.CaptureEventRequest{Event: "cli_panic", PropertiesJson: raw})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("PropertiesJson %q: got %v, want InvalidArgument", raw, err)
		}
	}
	if _, err := s.CaptureEvent(ctx, &pb.CaptureEventRequest{Event: "cli_panic", PropertiesJson: `{"command":"status"}`}); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
}

func TestPanicStackFingerprintIgnoresGoroutineAndArgs(t *testing.T) {
	a := []byte("goroutine 1 [running]:\nmain.foo(0xc0000100, 0x1)\n\t/Volumes/a/repo/libs/x.go:12 +0x1d\ngithub.com/Gozargah/Masir/libs/y.(*S).M(0xc0002)\n\t/Volumes/a/repo/apps/y.go:99 +0x2\n")
	b := []byte("goroutine 99 [running]:\nmain.foo(0xc0009999, 0x2)\n\t/Users/other/repo/libs/x.go:12 +0x2\ngithub.com/Gozargah/Masir/libs/y.(*S).M(0x123)\n\t/Users/other/repo/apps/y.go:99 +0x9\n")
	if coreanalytics.StackFingerprint(a) != coreanalytics.StackFingerprint(b) {
		t.Fatal("goroutine id, args or build root changed panic fingerprint")
	}
	c := []byte("goroutine 1 [running]:\nmain.foo(0xc0000100)\n\t/Volumes/a/repo/libs/x.go:13 +0x1d\n")
	if coreanalytics.StackFingerprint(a) == coreanalytics.StackFingerprint(c) {
		t.Fatal("different code location shared panic fingerprint")
	}
}

func TestDaemonPanicUsesStableStackFingerprint(t *testing.T) {
	s := analyticsServer(t)
	stack := func(id int) []byte {
		return []byte("goroutine " + fmt.Sprint(id) + " [running]:\nmain.foo(" + fmt.Sprintf("0x%x", id) + ")\n\t/Volumes/a/repo/libs/x.go:12 +0x1d\n")
	}
	s.TrackPanic("boom", stack(1))
	s.TrackPanic("boom", stack(2))
	events := recordedEvents(t, s)
	var fingerprints []any
	for _, e := range events {
		if e.Event == "daemon_panic" {
			fingerprints = append(fingerprints, e.Properties["stack_fingerprint"])
		}
	}
	if len(fingerprints) != 2 || fingerprints[0] == nil || fingerprints[0] != fingerprints[1] {
		t.Fatalf("stack fingerprints = %v", fingerprints)
	}
}

func TestAPanicIsRecordedWhileTheStateLockIsHeld(t *testing.T) {
	s := analyticsServer(t)
	s.initDiagnostics()
	s.mu.Lock()
	defer s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RecordPanic(context.Background(), "SetPower", "boom", []byte("goroutine 1 [running]:\n"))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recording a panic waited for the lock its handler holds")
	}
}

func TestApplyAnalyticsSettingOptOutPurgesWithoutEvent(t *testing.T) {
	s := analyticsServer(t)
	s.track("daemon_started", nil)
	s.applyAnalyticsSetting(false)
	if s.analytics.Enabled() {
		t.Fatal("analytics still enabled after opt-out")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "analytics", "outbox")); !os.IsNotExist(err) {
		t.Fatal("outbox survived opt-out")
	}
}

func TestUpdateSettingsAnalyticsPathPurgesOnOptOutAndRecordsOptIn(t *testing.T) {
	s := analyticsServer(t)
	s.track("daemon_started", nil)
	off := false
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{Analytics: &off}); err != nil {
		t.Fatal(err)
	}
	if s.analytics.Enabled() {
		t.Fatal("analytics still enabled after UpdateSettings opt-out")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "analytics", "outbox")); !os.IsNotExist(err) {
		t.Fatal("outbox survived UpdateSettings opt-out")
	}
	on := true
	if _, err := s.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{Analytics: &on}); err != nil {
		t.Fatal(err)
	}
	if !s.analytics.Enabled() {
		t.Fatal("analytics not enabled after UpdateSettings opt-in")
	}
	found := false
	for _, e := range recordedEvents(t, s) {
		if e.Event == "analytics_disabled" {
			t.Fatal("UpdateSettings opt-out queued analytics_disabled")
		}
		if e.Event == "analytics_enabled" && e.Properties["source"] == "settings" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing analytics_enabled event from UpdateSettings opt-in")
	}
}

func TestProbeSummaryIsBoundedAndContainsNoDestinations(t *testing.T) {
	s := analyticsServer(t)
	for range 100 {
		s.recordConnectivity(2*time.Millisecond, nil)
	}
	for range 20 {
		s.recordConnectivity(time.Second, errors.New("lookup private.example.com: no such host"))
	}
	s.flushConnectivity()
	events := recordedEvents(t, s)
	if len(events) != 2 {
		t.Fatalf("expected two summaries, got %d", len(events))
	}
	counts := map[string]float64{}
	for _, e := range events {
		if e.Event != "connectivity_summary" {
			t.Fatalf("unexpected event: %s", e.Event)
		}
		counts[e.Properties["outcome"].(string)] = e.Properties["count"].(float64)
		if _, ok := e.Properties["error_message"]; ok {
			t.Fatal("summary included private error text")
		}
	}
	if counts["success"] != 100 || counts["dns"] != 20 {
		t.Fatalf("summary counts=%v", counts)
	}
}
