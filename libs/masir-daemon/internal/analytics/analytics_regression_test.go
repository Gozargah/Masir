package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/posthog/posthog-go"
)

func purgedAnalyticsPaths(dir string) []string {
	return []string{
		filepath.Join(dir, identityFile),
		filepath.Join(dir, outboxDir),
		coreanalytics.SpoolDir(dir),
		filepath.Join(dir, pendingUpdateFile),
	}
}

func TestOptOutDoesNotFlushQueuedEvents(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"Ok"}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := coreanalytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MASIR_POSTHOG_HOST", srv.URL)
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	c := New(Options{Dir: dir, Version: "1.0.0", Enabled: true})
	if !c.Enabled() {
		t.Fatal("client did not open")
	}
	c.Track("daemon_started", map[string]any{"marker": "before-optout"})
	c.Track("analytics_disabled", map[string]any{"source": "settings"})
	c.SetEnabled(false)
	time.Sleep(150 * time.Millisecond)
	if got := requests.Load(); got != 0 {
		t.Fatalf("opt-out sent %d queued HTTP requests", got)
	}
	for _, p := range purgedAnalyticsPaths(dir) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("opt-out retained %s: %v", p, err)
		}
	}
	c.mu.Lock()
	enabled, api, id, gate := c.enabled, c.api, c.installID, c.gate
	c.mu.Unlock()
	c.deliveryMu.Lock()
	deliveries := len(c.deliveries)
	c.deliveryMu.Unlock()
	if enabled || api != nil || id != "" || gate != nil || deliveries != 0 {
		t.Fatalf("opt-out left in-memory state: enabled=%v api=%v id=%q gate=%v deliveries=%d", enabled, api != nil, id, gate != nil, deliveries)
	}
}

func TestNoIdentityCreatedOrRetainedWhenDisabled(t *testing.T) {
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Run("setting off", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("MASIR_ANALYTICS", "on")
		t.Setenv("DO_NOT_TRACK", "")
		c := New(Options{Dir: dir, Version: "1.0.0", Enabled: false})
		if c.Enabled() {
			t.Fatal("disabled client enabled")
		}
		c.Track("daemon_started", nil)
		if _, err := os.Stat(filepath.Join(dir, identityFile)); !os.IsNotExist(err) {
			t.Fatalf("identity created while disabled: %v", err)
		}
	})
	t.Run("disabled startup purges leftovers", func(t *testing.T) {
		dir := t.TempDir()
		if err := coreanalytics.MarkNoticeShown(dir); err != nil {
			t.Fatal(err)
		}
		if id, err := installID(dir); err != nil || id == "" {
			t.Fatal(id, err)
		}
		if err := os.MkdirAll(filepath.Join(dir, outboxDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, outboxDir, "old.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := coreanalytics.WriteSpool(dir, coreanalytics.Event{ID: coreanalytics.EventID(), Event: "cli_panic"}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, pendingUpdateFile), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MASIR_ANALYTICS", "on")
		t.Setenv("DO_NOT_TRACK", "")
		c := New(Options{Dir: dir, Version: "1.0.0", Enabled: false})
		if c.Enabled() {
			t.Fatal("disabled startup enabled analytics")
		}
		for _, p := range purgedAnalyticsPaths(dir) {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("disabled startup retained %s: %v", p, err)
			}
		}
	})
	t.Run("notice not shown", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("MASIR_ANALYTICS", "on")
		t.Setenv("DO_NOT_TRACK", "")
		c := New(Options{Dir: dir, Version: "1.0.0", Enabled: true})
		if c.Enabled() {
			t.Fatal("client enabled before notice")
		}
		c.Track("daemon_started", nil)
		if _, err := os.Stat(filepath.Join(dir, identityFile)); !os.IsNotExist(err) {
			t.Fatalf("identity created before notice: %v", err)
		}
	})
	for _, tc := range []struct{ name, key, value string }{
		{"do not track", "DO_NOT_TRACK", "1"},
		{"analytics env off", "MASIR_ANALYTICS", "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := coreanalytics.MarkNoticeShown(dir); err != nil {
				t.Fatal(err)
			}
			if id, err := installID(dir); err != nil || id == "" {
				t.Fatal(id, err)
			}
			spoolDir := coreanalytics.SpoolDir(dir)
			if err := os.MkdirAll(spoolDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(spoolDir, "event.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			outbox := filepath.Join(dir, outboxDir)
			if err := os.MkdirAll(outbox, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(outbox, "a.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, pendingUpdateFile), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MASIR_ANALYTICS", "on")
			t.Setenv("DO_NOT_TRACK", "")
			t.Setenv(tc.key, tc.value)
			c := New(Options{Dir: dir, Version: "1.0.0", Enabled: true})
			if c.Enabled() || c.installID != "" {
				t.Fatal("environment opt-out enabled analytics")
			}
			c.Track("daemon_started", nil)
			for _, p := range purgedAnalyticsPaths(dir) {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("environment opt-out retained %s: %v", p, err)
				}
			}
		})
	}
}

func TestReEnableFailsClosedWhenFreshIdentityCannotBeCreated(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeSink{}
	withFakeSink(t, fake)
	if err := coreanalytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	c := New(Options{Dir: dir, Version: "1.0.0", Enabled: true})
	if !c.Enabled() {
		t.Fatal("initial enable failed")
	}
	c.SetEnabled(false)
	// Make removing/creating the identity fail by obstructing the path.
	path := filepath.Join(dir, identityFile)
	if err := os.MkdirAll(filepath.Join(path, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.SetEnabled(true)
	if c.Enabled() || c.installID != "" {
		t.Fatalf("re-enable reused/kept identity despite failure: enabled=%v id=%q", c.Enabled(), c.installID)
	}
	c.Track("daemon_started", nil)
	if len(fake.events) != 0 {
		t.Fatalf("events sent without a fresh identity: %d", len(fake.events))
	}
}

type closeCheckSink struct {
	closed bool
	check  func()
}

func (s *closeCheckSink) Enqueue(posthog.Message) error { return nil }
func (s *closeCheckSink) Close() error {
	if s.check != nil {
		s.check()
	}
	s.closed = true
	return nil
}

func TestOptOutPurgesBeforeClosingAndClearsMemory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "analytics"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, identityFile), []byte(`{"installId":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pendingUpdateFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := coreanalytics.WriteSpool(dir, coreanalytics.Event{ID: coreanalytics.EventID(), Event: "cli_panic"}); err != nil {
		t.Fatal(err)
	}
	sink := &closeCheckSink{}
	c := &Client{dir: dir, installID: "old", enabled: true, desired: true, api: sink}
	c.Track("daemon_started", nil)
	if len(c.deliveries) == 0 {
		t.Fatal("track did not record delivery bookkeeping")
	}
	purgedBeforeClose := false
	sink.check = func() {
		for _, p := range purgedAnalyticsPaths(dir) {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("file %s still present when SDK.Close ran: %v", p, err)
			}
		}
		purgedBeforeClose = true
	}
	c.SetEnabled(false)
	if !sink.closed || !purgedBeforeClose {
		t.Fatal("disable did not purge before close")
	}
	if c.installID != "" || c.enabled || c.api != nil || c.gate != nil || len(c.deliveries) != 0 {
		t.Fatalf("disable retained memory: id=%q enabled=%v api=%v deliveries=%v", c.installID, c.enabled, c.api != nil, c.deliveries)
	}
	if c.needsFreshID != true {
		t.Fatal("opt-out did not require a fresh identity")
	}
}

func TestOutboxSuccessRemovesFileImmediatelyAndRejectsUnsafeIDs(t *testing.T) {
	dir := t.TempDir()
	sink := &fakeSink{}
	c := &Client{dir: dir, installID: "install", enabled: true, api: sink}
	c.Track("daemon_started", nil)
	if len(sink.events) != 1 {
		t.Fatal("event not queued")
	}
	id := sink.events[0].Uuid
	path := filepath.Join(dir, outboxDir, id+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	c.Success(sink.events[0].APIfy())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful acknowledgement left outbox file: %v", err)
	}
	if len(c.deliveries) != 0 {
		t.Fatalf("ack left delivery bookkeeping: %v", c.deliveries)
	}
	if err := os.WriteFile(filepath.Join(dir, outboxDir, "victim.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "escape.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Success(posthog.CaptureInApi{Uuid: "../../escape"})
	c.Success(posthog.CaptureInApi{Uuid: "victim"})
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("unsafe ack deleted outside file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, outboxDir, "victim.json")); err != nil {
		t.Fatalf("invalid event id ack touched file: %v", err)
	}
}

func TestDrainOutboxBoundsDeliveryBookkeeping(t *testing.T) {
	dir := t.TempDir()
	outbox := filepath.Join(dir, outboxDir)
	if err := os.MkdirAll(outbox, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < maxOutboxEvents+10; i++ {
		id := coreanalytics.EventID()
		q := queuedEvent{Capture: &posthog.Capture{
			Uuid: id, DistinctId: "install", Event: "daemon_started", Timestamp: now,
		}}
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outbox, id+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sink := &fakeSink{}
	c := &Client{dir: dir, installID: "install", enabled: true, api: sink}
	c.DrainOutbox(context.Background())
	if len(sink.events) > maxOutboxEvents {
		t.Fatalf("replayed %d events over cap %d", len(sink.events), maxOutboxEvents)
	}
	if len(c.deliveries) > maxOutboxEvents {
		t.Fatalf("delivery bookkeeping grew to %d", len(c.deliveries))
	}
}

type eventSink struct {
	mu         sync.Mutex
	captures   []posthog.Capture
	exceptions []posthog.Exception
}

func (s *eventSink) Enqueue(m posthog.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch e := m.(type) {
	case posthog.Capture:
		s.captures = append(s.captures, e)
	case posthog.Exception:
		s.exceptions = append(s.exceptions, e)
	}
	return nil
}
func (s *eventSink) Close() error { return nil }

func TestErrorOptionsMakeExceptionEmissionExplicit(t *testing.T) {
	sink := &eventSink{}
	c := &Client{dir: t.TempDir(), installID: "install", enabled: true, api: sink}
	c.TrackError("xray_apply_failed", errors.New("listen tcp 127.0.0.1:7890: address already in use"), nil, false)
	if len(sink.exceptions) != 0 {
		t.Fatal("expected xray apply failure emitted an exception")
	}
	if len(sink.captures) != 1 {
		t.Fatalf("captures = %d", len(sink.captures))
	}
	if _, ok := sink.captures[0].Properties["error_message"]; ok {
		t.Fatal("expected failure retained error message")
	}
	c.TrackError("daemon_error", errors.New("dial tcp: i/o timeout"), nil, true)
	if len(sink.exceptions) != 1 {
		t.Fatal("unexpected timeout error did not emit an explicit exception")
	}
	c.TrackErrorWithOptions("daemon_error", errors.New("permission denied"), nil, ErrorOptions{UnexpectedMessage: true, Exception: false})
	if len(sink.exceptions) != 1 {
		t.Fatal("exception emitted with Exception=false")
	}
	if len(sink.captures) != 3 {
		t.Fatalf("captures = %d", len(sink.captures))
	}
	if msg, _ := sink.captures[2].Properties["error_message"].(string); msg == "" {
		t.Fatal("UnexpectedMessage=true did not retain scrubbed message")
	}
	c.TrackErrorWithOptions("daemon_error", errors.New("permission denied"), nil, ErrorOptions{UnexpectedMessage: false, Exception: true})
	if len(sink.exceptions) != 2 {
		t.Fatal("explicit exception option did not emit")
	}
}

// An outbox written by an older version can hold a timezone; it must not be sent.
func TestOutboxReplayDropsTimezone(t *testing.T) {
	in := posthog.Properties{"$timezone": "Asia/Tehran", "tz_abbrev": "+0330", "utc_offset_minutes": 210, "arch": "arm64"}
	out := replayProperties(in)
	for _, key := range []string{"$timezone", "tz_abbrev", "utc_offset_minutes"} {
		if _, ok := out[key]; ok {
			t.Errorf("replay kept %s", key)
		}
	}
	if out["arch"] != "arm64" || out["$process_person_profile"] != false {
		t.Fatalf("replay = %v", out)
	}
}

type switchProxy struct{ up atomic.Bool }

func (p *switchProxy) Running() bool { return p.up.Load() }
func (p *switchProxy) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("unused")
}

// Events recorded while no server is connected wait in the outbox instead of being
// handed to the SDK, which would try to send them.
func TestEventsWaitForTheProxy(t *testing.T) {
	sink, proxy := &eventSink{}, &switchProxy{}
	c := &Client{dir: t.TempDir(), installID: "install", enabled: true, api: sink, proxy: proxy}
	c.Track("daemon_started", nil)
	c.DrainOutbox(context.Background())
	if len(sink.captures) != 0 {
		t.Fatalf("sent %d events without a proxy", len(sink.captures))
	}
	if failures, drops := c.DeliveryStats(); failures != 0 || drops != 0 {
		t.Fatalf("waiting counted as failures=%d drops=%d", failures, drops)
	}
	proxy.up.Store(true)
	c.DrainOutbox(context.Background())
	if len(sink.captures) != 1 {
		t.Fatalf("sent %d events once the proxy was up, want 1", len(sink.captures))
	}
}

// There is no direct route, even when the proxy fails.
func TestTransportNeverConnectsDirectly(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for name, proxy := range map[string]Proxy{"none": nil, "failing": &switchProxy{}} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("{}"))
		if _, err := newTransport(proxy).RoundTrip(req); err == nil {
			t.Errorf("%s proxy: request succeeded", name)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("connected directly %d times", hits.Load())
	}
}

type safeSink struct {
	mu     sync.Mutex
	events int
	closed int
}

func (s *safeSink) Enqueue(posthog.Message) error {
	s.mu.Lock()
	s.events++
	s.mu.Unlock()
	return nil
}
func (s *safeSink) Close() error {
	s.mu.Lock()
	s.closed++
	s.mu.Unlock()
	return nil
}

func TestConcurrentSetEnabledAndTrackKeepConsentConsistent(t *testing.T) {
	dir := t.TempDir()
	sink := &safeSink{}
	old := newPostHog
	newPostHog = func(string, posthog.Config) (enqueuer, error) { return sink, nil }
	t.Cleanup(func() { newPostHog = old })
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	if err := coreanalytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		c := New(Options{Dir: dir, Version: "1.0.0", Enabled: false})
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			c.SetEnabled(true)
			c.Track("daemon_started", nil)
		}()
		go func() {
			defer wg.Done()
			<-start
			c.Track("daemon_started", nil)
			c.SetEnabled(false)
		}()
		close(start)
		wg.Wait()
		c.mu.Lock()
		if !c.desired && (c.enabled || c.api != nil || c.installID != "" || c.gate != nil) {
			c.mu.Unlock()
			t.Fatalf("iteration %d: desired=false but enabled=%v api=%v id=%q", i, c.enabled, c.api != nil, c.installID)
		}
		if c.desired != c.enabled {
			c.mu.Unlock()
			t.Fatalf("iteration %d: desired=%v enabled=%v", i, c.desired, c.enabled)
		}
		c.mu.Unlock()
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.events < 0 {
		t.Fatal("unreachable")
	}
}

func TestSpoolStartupPreservesDisabledConsent(t *testing.T) {
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	t.Run("setting off", func(t *testing.T) {
		dir := t.TempDir()
		if err := coreanalytics.MarkNoticeShown(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":false}`), 0o600); err != nil {
			t.Fatal(err)
		}
		SpoolStartup(dir, "0.1.3", "socket", errors.New("startup failed"))
		if _, err := os.Stat(coreanalytics.SpoolDir(dir)); !os.IsNotExist(err) {
			t.Fatalf("spooled startup failure while disabled: %v", err)
		}
	})
	t.Run("environment off", func(t *testing.T) {
		dir := t.TempDir()
		if err := coreanalytics.MarkNoticeShown(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"analytics":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MASIR_ANALYTICS", "off")
		SpoolStartup(dir, "0.1.3", "socket", errors.New("startup failed"))
		if _, err := os.Stat(coreanalytics.SpoolDir(dir)); !os.IsNotExist(err) {
			t.Fatalf("spooled startup failure during env opt-out: %v", err)
		}
	})
	t.Run("missing settings defaults after notice", func(t *testing.T) {
		dir := t.TempDir()
		if err := coreanalytics.MarkNoticeShown(dir); err != nil {
			t.Fatal(err)
		}
		SpoolStartup(dir, "0.1.3", "socket", errors.New("startup failed"))
		entries, err := os.ReadDir(coreanalytics.SpoolDir(dir))
		if err != nil || len(entries) != 1 {
			t.Fatalf("fresh-install startup failure not spooled: entries=%d err=%v", len(entries), err)
		}
	})
}

func TestDisabledReplayClearsSpoolWithoutOpening(t *testing.T) {
	dir := t.TempDir()
	if err := coreanalytics.WriteSpool(dir, coreanalytics.Event{ID: coreanalytics.EventID(), Event: "cli_panic"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	if err := coreanalytics.MarkNoticeShown(dir); err != nil {
		t.Fatal(err)
	}
	c := New(Options{Dir: dir, Version: "1.0.0", Enabled: false})
	c.DrainSpool(context.Background())
	if c.Enabled() {
		t.Fatal("disabled client enabled during spool replay")
	}
	if entries, err := os.ReadDir(coreanalytics.SpoolDir(dir)); err == nil && len(entries) != 0 {
		t.Fatalf("disabled spool replay kept %d files", len(entries))
	}
	if _, err := os.Stat(filepath.Join(dir, identityFile)); !os.IsNotExist(err) {
		t.Fatalf("disabled spool replay created identity: %v", err)
	}
}
