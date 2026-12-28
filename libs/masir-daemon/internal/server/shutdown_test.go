package server

import (
	"context"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A supervisor's stop (launchd's bootout, systemd's stop) reaches the daemon as a signal,
// not as a Shutdown call. It must still end the streams clients hold — the app keeps a
// status and a traffic stream open — or the graceful stop waits until the supervisor
// kills the process, and the install that asked for it looks stuck.
func TestBeginShutdownEndsEveryStream(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	if !s.xray.Running() {
		t.Fatal("setup: xray didn't start")
	}
	client := dialInProcess(t, s)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status, err := client.WatchStatus(ctx, &pb.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	logs, err := client.StreamLogs(ctx, &pb.StreamLogsRequest{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	// Let both handlers start, so the stop has streams to end.
	if _, err := status.Recv(); err != nil {
		t.Fatal(err)
	}
	if _, err := logs.Recv(); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	s.BeginShutdown()
	s.BeginShutdown() // a signal can race a client's Shutdown; a second call must be safe

	ended := make(chan string, 2)
	go func() {
		for {
			if _, err := status.Recv(); err != nil {
				ended <- "status"
				return
			}
		}
	}()
	go func() {
		for {
			if _, err := logs.Recv(); err != nil {
				ended <- "logs"
				return
			}
		}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-ended:
		case <-time.After(3 * time.Second):
			t.Fatalf("%d of 2 streams still running after BeginShutdown", 2-i)
		}
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("streams took %v to end after BeginShutdown", took)
	}
	if s.xray.Running() {
		t.Fatal("TUN and proxy still run after BeginShutdown")
	}
	select {
	case <-s.Stopped():
	case <-time.After(time.Second):
		t.Fatal("BeginShutdown didn't signal Stopped")
	}
}

func TestBeginShutdownBoundsCollectionWaitingForStateLock(t *testing.T) {
	s := newTestServer(t)
	s.mu.Lock()
	done := make(chan struct{})
	go func() {
		s.BeginShutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		s.mu.Unlock()
		t.Fatal("shutdown waited indefinitely for traffic collection")
	}
	s.mu.Unlock()
	select {
	case <-s.Stopped():
	default:
		t.Fatal("shutdown did not signal stopped")
	}
}

func TestOnlyARestartHoldsTraffic(t *testing.T) {
	for _, restart := range []bool{true, false} {
		s := newTestServer(t)
		on(t, s)
		held := 0
		s.HoldTrafficWith(func() {
			held++
			if !s.xray.Running() {
				t.Error("traffic is held only after the tunnel went down")
			}
		})
		s.restart.Store(restart)
		s.BeginShutdown()
		if want := map[bool]int{true: 1, false: 0}[restart]; held != want {
			t.Errorf("restart=%v held traffic %d times, want %d", restart, held, want)
		}
	}
}

func TestStatusHasNoTunnelOnceShutdownClosedIt(t *testing.T) {
	s := newTestServer(t)
	s.mu.Lock()
	s.running.tun = true
	s.mu.Unlock()
	tun := func() bool {
		r, err := s.GetStatus(t.Context(), &pb.GetStatusRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return r.GetStatus().GetTunRunning()
	}
	s.restart.Store(true)
	s.HoldTrafficWith(func() {
		if !tun() {
			t.Error("the hold would find no tunnel to hold traffic for")
		}
	})
	s.BeginShutdown()
	if tun() {
		t.Error("the tunnel is down, but the status says it runs")
	}
}

func TestShutdownChecksAgainWhetherTrafficIsHeld(t *testing.T) {
	old := trafficHeld
	defer func() { trafficHeld = old }()
	s := newTestServer(t)
	var down []bool
	trafficHeld = func() bool {
		down = append(down, s.down.Load())
		return len(down) == 1
	}
	s.BeginShutdown()
	if len(down) != 2 || down[0] || !down[1] {
		t.Fatalf("asked with the tunnel reported down: %v, want before and after", down)
	}
}
