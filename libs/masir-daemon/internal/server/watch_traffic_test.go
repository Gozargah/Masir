package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

type trafficSink struct {
	grpc.ServerStream
	ctx context.Context
	got chan *pb.WatchTrafficResponse
}

func (s *trafficSink) Context() context.Context { return s.ctx }
func (s *trafficSink) Send(r *pb.WatchTrafficResponse) error {
	s.got <- r
	return nil
}

func watchTraffic(t *testing.T, s *Server, interval time.Duration) *trafficSink {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	sink := &trafficSink{ctx: ctx, got: make(chan *pb.WatchTrafficResponse, 100)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.WatchTraffic(&pb.WatchTrafficRequest{IntervalMs: uint32(interval.Milliseconds())}, sink)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return sink
}

func (s *trafficSink) next(t *testing.T, within time.Duration, why string) *pb.WatchTrafficResponse {
	t.Helper()
	select {
	case r := <-s.got:
		return r
	case <-time.After(within):
		t.Fatalf("no reading within %s: %s", within, why)
		return nil
	}
}

func (s *trafficSink) silent(t *testing.T) {
	t.Helper()
	select {
	case r := <-s.got:
		t.Fatalf("a reading while Xray is down: %+v", r)
	case <-time.After(3 * minTrafficInterval):
	}
}

// The panel shows zero until the first reading, so that one can't wait for the interval.
func TestWatchTrafficAnswersBeforeTheFirstInterval(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	watchTraffic(t, s, time.Minute).next(t, 2*time.Second, "the first one waited too long")
}

// Without a reading, whoever watches would go on showing the last speed.
func TestWatchTrafficSaysZeroOnceXrayStops(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	sink := watchTraffic(t, s, minTrafficInterval)
	sink.next(t, 5*time.Second, "Xray runs")
	downloadThroughProxy(t, s)
	// From here on the totals aren't zero, so an idle reading can't pass for the last one.
	for sink.next(t, 5*time.Second, "the download was not counted").DownlinkBps == 0 {
	}
	if err := s.xray.Close(); err != nil {
		t.Fatal(err)
	}
	// Readings from before the stop can still be queued. Their totals aren't zero.
	last := sink.next(t, 5*time.Second, "Xray stopped")
	for last.DownlinkTotal != 0 {
		last = sink.next(t, 5*time.Second, "Xray stopped")
	}
	if last.DownlinkBps != 0 || last.UplinkBps != 0 || last.UplinkTotal != 0 {
		t.Fatalf("the reading after Xray stopped = %+v, want zero", last)
	}
	sink.silent(t)
}

// A zero that nobody measured must not look like a reading, as to `masir traffic --json | head -1`.
func TestWatchTrafficSaysNothingWhileXrayIsDown(t *testing.T) {
	s := newTestServer(t)
	sink := watchTraffic(t, s, minTrafficInterval)
	sink.silent(t)
	on(t, s)
	sink.next(t, 5*time.Second, "Xray came up")
}

func downloadThroughProxy(t *testing.T, s *Server) {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 100<<10))
	}))
	defer site.Close()
	proxy := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", s.state.Settings.ProxyPort)}
	// No keep-alive: on Linux, Xray can count a connection only once it has ended.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
	resp, err := client.Get(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if n, err := io.Copy(io.Discard, resp.Body); err != nil || n != 100<<10 {
		t.Fatalf("downloaded %d bytes with status %d: %v", n, resp.StatusCode, err)
	}
}
