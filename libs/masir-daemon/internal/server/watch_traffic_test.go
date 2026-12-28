package server

import (
	"context"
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

// The panel shows zero until the first reading, so that one can't wait for the interval.
func TestWatchTrafficAnswersBeforeTheFirstInterval(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	watchTraffic(t, s, time.Minute).next(t, 5*time.Second, "the first one waited for the interval")
}

// Without a reading, whoever watches would go on showing the last speed.
func TestWatchTrafficSaysZeroOnceXrayStops(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	sink := watchTraffic(t, s, minTrafficInterval)
	sink.next(t, 5*time.Second, "Xray runs")
	if err := s.xray.Close(); err != nil {
		t.Fatal(err)
	}
	// Readings from before the stop can still be queued; only silence ends the stream of them.
	var last *pb.WatchTrafficResponse
	for quiet := false; !quiet; {
		select {
		case last = <-sink.got:
		case <-time.After(4 * minTrafficInterval):
			quiet = true
		}
	}
	if last == nil || last.DownlinkBps != 0 || last.UplinkBps != 0 || last.DownlinkTotal != 0 {
		t.Fatalf("the last reading after Xray stopped = %+v, want zero", last)
	}
}
