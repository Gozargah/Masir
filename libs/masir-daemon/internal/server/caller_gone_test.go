package server

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// queued runs call while another change holds lock, and returns its error after the caller
// gave up and the other change ended.
func queued(t *testing.T, lock interface {
	Lock()
	Unlock()
}, call func(ctx context.Context) error) error {
	t.Helper()
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	lock.Lock()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	time.Sleep(50 * time.Millisecond) // it waits now; were it later, its caller would be gone all the same
	leave()
	lock.Unlock()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the change never ended")
		return nil
	}
}

// A person who gave up, and did something else since, must not get the old request later.
func TestAQueuedChangeIsRefusedOnceItsCallerLeft(t *testing.T) {
	s := newTestServer(t)
	sub, cfgs := addSub(t, s, "One", "Two")
	ctx := context.Background()
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: cfgs["One"]}); err != nil {
		t.Fatal(err)
	}
	local, err := s.DuplicateConfig(ctx, &pb.DuplicateConfigRequest{SubscriptionId: sub, ConfigId: cfgs["One"], Name: "Mine"})
	if err != nil {
		t.Fatal(err)
	}
	on(t, s)
	running := s.xray.Running()
	port := uint32(freePort(t))
	before := s.status()

	for name, call := range map[string]func(ctx context.Context) error{
		"power": func(ctx context.Context) error {
			_, err := s.SetPower(ctx, &pb.SetPowerRequest{On: false})
			return err
		},
		"setting": func(ctx context.Context) error {
			_, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ProxyPort: &port})
			return err
		},
		"rule": func(ctx context.Context) error {
			_, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "late", RuleJson: `{"domain":["full:late.example"]}`, Target: "block"})
			return err
		},
		"server": func(ctx context.Context) error {
			_, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: cfgs["Two"]})
			return err
		},
		"server's edit": func(ctx context.Context) error {
			renamed := "Renamed"
			_, err := s.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: local.Config.Id, Name: &renamed})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := queued(t, &s.mu, call); status.Code(err) != codes.Canceled {
				t.Fatalf("got %v, want it refused as cancelled", err)
			}
		})
	}

	after := s.status()
	if after.Revision != before.Revision {
		t.Errorf("a refused change was announced: revision %d, was %d", after.Revision, before.Revision)
	}
	if s.xray.Running() != running || after.ActiveConfigId != cfgs["One"] || after.Settings.ProxyPort != before.Settings.ProxyPort || len(s.state.Rules) != 0 {
		t.Errorf("a refused change took effect: %v", after)
	}
	if c, err := s.subs.Config(subs.LocalID, local.Config.Id); err != nil || c.Name != "Mine" {
		t.Errorf("the server is %q (%v), want it as it was", c.Name, err)
	}
	if saved, err := store.Load(s.dir); err != nil || len(saved.Rules) != 0 {
		t.Errorf("a refused change was saved: %v, %v", saved, err)
	}
}

// Xray's own lock is the second queue, behind an update of the geo data.
func TestAChangeThatWaitsForXrayIsRefusedOnceItsCallerLeft(t *testing.T) {
	s := newTestServer(t)
	sub, cfgs := addSub(t, s, "One", "Two")
	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: cfgs["One"]}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	err := queued(t, &s.xrayMu, func(ctx context.Context) error {
		_, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: cfgs["Two"]})
		return err
	})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("got %v, want it refused as cancelled", err)
	}
	if st := s.status(); st.ActiveConfigId != cfgs["One"] || st.LastError != "" || !st.XrayRunning {
		t.Errorf("status after a refused choice: %v", st)
	}
}

// Past the queue a change is finished and saved, whoever still waits for it.
func TestAChangeBeingAppliedIsSavedThoughItsCallerLeft(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	ctx, leave := context.WithCancel(context.Background())
	err := s.changeWith(ctx, "", func(st *store.State) error {
		return st.AddRule("kept", []byte(`{"domain":["full:kept.example"]}`), store.Target{Kind: store.TargetBlock}, false)
	}, changeHooks{save: func(prev, next store.State) error {
		leave() // Xray runs it already
		return s.saveDiff(prev, next)
	}})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load(s.dir)
	if err != nil || len(saved.Rules) != 1 || len(s.state.Rules) != 1 {
		t.Fatalf("saved rules %v (%v), in use %v", saved.Rules, err, s.state.Rules)
	}
}

// Quitting the app turns masir off and doesn't wait long. Behind a slow change that Off is
// still to come when the app is gone.
func TestTheQuitsOffOutlivesTheApp(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	c := dialInProcess(t, s)
	s.mu.Lock()
	ctx, cancel := context.WithTimeout(client.LastWord(context.Background()), 100*time.Millisecond)
	defer cancel()
	_, err := c.SetPower(ctx, &pb.SetPowerRequest{On: false})
	time.Sleep(50 * time.Millisecond)
	s.mu.Unlock()
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("setup: the app got %v, want its timeout", err)
	}
	for end := time.Now().Add(5 * time.Second); s.xray.Running(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("masir stays on after the app quit")
		}
	}
	s.mu.Lock() // the change is saved by then
	defer s.mu.Unlock()
	if s.state.Settings.Power {
		t.Error("the Off isn't saved")
	}
}

// A saved removal is applied though the person who asked for it is gone: a refusal now would
// leave an error about a change nobody can take back.
func TestASavedRemovalIsAppliedThoughItsCallerLeft(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	ctx, leave := context.WithCancel(context.Background())
	leave()
	s.subscriptionsChanged(ctx)
	if s.lastErr != "" {
		t.Fatalf("the status says %q", s.lastErr)
	}
}

func TestAProbeAnswersWithinWhatTheClientWaits(t *testing.T) {
	old := probeBudget
	probeBudget = 300 * time.Millisecond
	t.Cleanup(func() { probeBudget = old })
	l := blackhole(t)
	s := newTestServer(t)
	start := time.Now()
	res, err := s.TestLatency(context.Background(), &pb.TestLatencyRequest{XrayConfigJson: `{"outbounds":[{"protocol":"freedom"}]}`, ProbeUrl: "http://" + l})
	if err != nil || res.Error == "" {
		t.Fatalf("got %v, %v; want a failed probe as the answer", res, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("it took %s", took)
	}
}

// blackhole is an address that accepts connections and never answers.
func blackhole(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}
