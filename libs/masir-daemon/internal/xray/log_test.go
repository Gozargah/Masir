package xray

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	applog "github.com/xtls/xray-core/app/log"
	clog "github.com/xtls/xray-core/common/log"
	"github.com/xtls/xray-core/common/platform"
)

func TestLogSinkLevels(t *testing.T) {
	var gotLevel, gotMsg string
	h := &teeHandler{level: clog.Severity_Warning, sink: func(level, msg string) {
		gotLevel, gotMsg = level, msg
	}}
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: "there is a problem"})
	if gotLevel != "warn" || gotMsg != "there is a problem" {
		t.Fatalf("warning = %q %q", gotLevel, gotMsg)
	}
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Error, Content: "it failed"})
	if gotLevel != "error" || gotMsg != "it failed" {
		t.Fatalf("error = %q %q", gotLevel, gotMsg)
	}
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Info, Content: "a detail"})
	if gotMsg != "it failed" {
		t.Fatalf("a message below the level got through: %q", gotMsg)
	}
}

func TestErrorLogMasksAddresses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "error.log")
	var got string
	SetLogSink(func(_, msg string) { got = msg })
	t.Cleanup(func() { SetLogSink(nil) })
	h, err := newErrorLog(&applog.Config{ErrorLogPath: path, ErrorLogLevel: clog.Severity_Warning, MaskAddress: "half"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: "failed to dial 192.0.2.7:443"})
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = "failed to dial 192.0.*.*:443"
	if got != want || !strings.Contains(string(file), "[Warning] "+want) {
		t.Fatalf("sink %q, file %q; want %q", got, file, want)
	}
}

// Latency tests create Xray instances in helper processes. The main
// instance must continue feeding the log stream without a log-level toggle.
func TestLogSinkSurvivesLatencyTests(t *testing.T) {
	for _, mode := range []string{"each", "delay", "failed-delay"} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			seen := map[string]bool{}
			SetLogSink(func(_ string, msg string) {
				mu.Lock()
				seen[msg] = true
				mu.Unlock()
			})
			t.Cleanup(func() { SetLogSink(nil) })
			logPath := filepath.Join(t.TempDir(), "xray-error.log")
			raw, err := json.Marshal(map[string]any{
				"log":       map[string]any{"loglevel": "info", "error": logPath},
				"outbounds": []any{map[string]any{"tag": "direct", "protocol": "freedom"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := ParseProfile(raw, logPath)
			if err != nil {
				t.Fatal(err)
			}
			startCore(t, p)
			assertLog := func(text string) {
				t.Helper()
				clog.Record(&clog.GeneralMessage{Severity: clog.Severity_Info, Content: text})
				mu.Lock()
				got := seen[text]
				mu.Unlock()
				if !got {
					t.Errorf("main info log missing from stream: %s", text)
				}
			}
			assertLog("before probe")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertLog("during probe")
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			opt := LatencyOptions{URL: srv.URL, Attempts: 1}
			switch mode {
			case "each":
				MeasureEach(context.Background(), []Probe{{Tag: "probe", Outbound: json.RawMessage(`{"protocol":"freedom"}`)}}, opt, 1, func(_ string, _ time.Duration, err error) {
					if err != nil {
						t.Error(err)
					}
				})
			case "delay":
				if _, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), opt); err != nil {
					t.Fatal(err)
				}
			case "failed-delay":
				bad := []byte(`{"outbounds":[]}`)
				if _, err := MeasureDelay(context.Background(), bad, LatencyOptions{Full: true}); err == nil {
					t.Fatal("wanted instance creation failure")
				}
			}
			assertLog("after probe")
		})
	}
}

// Restoring globals after core.New is too late: initialization itself mutates
// process-wide state. Probes must never initialize Xray in the daemon process.
func TestLatencyDoesNotInitializeXrayInParent(t *testing.T) {
	var reloads atomic.Int32
	platform.RegisterEnvReload(func() error { reloads.Add(1); return nil })
	before := reloads.Load()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{URL: srv.URL, Attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := reloads.Load() - before; got != 0 {
		t.Fatalf("probe initialized Xray in the parent process %d times", got)
	}
}

// A server that fails all day writes a lot, and the root daemon's log is in memory on Linux.
func TestErrorLogStaysBounded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "error.log")
	open := func() *teeHandler {
		t.Helper()
		h, err := newErrorLog(&applog.Config{ErrorLogPath: path, ErrorLogLevel: clog.Severity_Warning}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	line := strings.Repeat("x", 64<<10)
	write := func(h *teeHandler, bytes int) {
		for range bytes / len(line) {
			h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: line})
		}
	}

	// The size counts what an earlier start wrote.
	h := open()
	write(h, maxErrorLog*3/4)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	h = open()
	write(h, maxErrorLog*2)
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: "the newest"})
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("log files = %v, want the log and one older", entries)
	}
	for _, name := range []string{path, path + ".1"} {
		fi, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() == 0 || fi.Size() > maxErrorLog {
			t.Errorf("%s has %d bytes, want at most %d", name, fi.Size(), maxErrorLog)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", name, fi.Mode())
		}
	}
	if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), "the newest") {
		t.Fatalf("the newest message isn't in the log: %v", err)
	}

	// A log that grew for months before there was a limit isn't worth keeping.
	if err := os.Truncate(path, 20*maxErrorLog); err != nil {
		t.Fatal(err)
	}
	h = open()
	write(h, len(line))
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + ".1"} {
		if fi, err := os.Stat(name); err == nil && fi.Size() > maxErrorLog {
			t.Errorf("%s still has %d bytes", name, fi.Size())
		}
	}
	// Closed means released: Windows refuses to remove an open file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: "late"})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a message after Close opened the log again: %v", err)
	}
}

// Xray can echo a value of any size from a subscription, and rotating makes no room for a
// record that is larger than the whole file.
func TestErrorLogCutsAHugeRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "error.log")
	h, err := newErrorLog(&applog.Config{ErrorLogPath: path, ErrorLogLevel: clog.Severity_Warning}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	const records = 4
	for pad := range records { // the cut lands on every byte of a character
		h.Handle(&clog.GeneralMessage{Severity: clog.Severity_Warning, Content: "bad value " + strings.Repeat("x", pad) + strings.Repeat("世", maxErrorLog/2)})
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxErrorLog {
		t.Fatalf("the log has %d bytes, want at most %d", len(raw), maxErrorLog)
	}
	if !utf8.Valid(raw) || !strings.HasSuffix(string(raw), "\n") {
		t.Errorf("a character was cut in half, or the last line doesn't end: %q", raw[max(0, len(raw)-20):])
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != records {
		t.Fatalf("%d lines, want one for each of %d records", len(lines), records)
	}
	for _, line := range lines {
		if len(line) >= maxErrorRecord || len(line) < maxErrorRecord-10 {
			t.Errorf("a line has %d bytes, want about %d", len(line), maxErrorRecord)
		}
		if _, err := time.Parse("2006/01/02 15:04:05.000000", line[:26]); err != nil || !strings.Contains(line[:100], "bad value ") {
			t.Errorf("the record lost its beginning: %q", line[:100])
		}
	}

	// The logger must not take the cut for a short write, and the caller keeps its bytes.
	record := []byte(strings.Repeat("y", maxErrorLog+1) + "\n")
	if n, err := h.file.Write(record); n != len(record) || err != nil {
		t.Errorf("write = %d, %v, want %d", n, err, len(record))
	}
	if strings.Trim(string(record), "y") != "\n" {
		t.Error("the write changed the caller's record")
	}
}
