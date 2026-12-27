package server

import (
	"bytes"
	"context"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// What is prepared while masir is off is only used if turning on asks for exactly it.
func TestNextStartIsWhatTurningOnRuns(t *testing.T) {
	s := newTestServer(t)
	sub, ids := addSub(t, s, "A", "B")
	ctx := context.Background()
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: ids["A"]}); err != nil {
		t.Fatal(err)
	}
	p := s.nextStart()
	if p == nil {
		t.Fatal("nothing to prepare while off")
	}
	want, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if s.state.Settings.Power {
		t.Fatal("preparing turned masir on")
	}
	s.prepareStart()
	if _, err := s.SetPower(ctx, &pb.SetPowerRequest{On: true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.config, want) {
		t.Fatalf("prepared\n%s\nran\n%s", want, s.config)
	}
	if s.nextStart() != nil {
		t.Fatal("prepares a start while Xray runs")
	}
	if _, err := s.SetPower(ctx, &pb.SetPowerRequest{On: false}); err != nil {
		t.Fatal(err)
	}
	s.StartIdle()
	if s.nextStart() != nil {
		t.Fatal("an idle daemon prepares a start")
	}
}
