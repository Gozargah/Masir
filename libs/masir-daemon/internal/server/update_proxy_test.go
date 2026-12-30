package server

import (
	"context"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// After the proxy failed an update's request and the direct path answered, requests start
// directly for a while. That is about the server that failed: one selected a moment later,
// or an Xray that has started again, must carry the next request first, or an update on a
// network that drops GitHub waits out the direct path with a working proxy at hand.
func TestAnotherProxyEndsTheRestOfUpdateRequests(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	sub, ids := addSub(t, s, "A", "B")
	sel := func(name string) {
		t.Helper()
		if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: ids[name]}); err != nil {
			t.Fatal(err)
		}
	}
	sel("A")
	on(t, s)

	s.updProxyRest.Start()
	// A change that leaves the server as it is says nothing new about it.
	if _, err := s.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_DIRECT}); err != nil {
		t.Fatal(err)
	}
	if !s.updProxyRest.Resting() {
		t.Fatal("a change of the fallback ended the rest of the same server")
	}

	sel("B")
	if s.updProxyRest.Resting() {
		t.Fatal("update requests still start directly after another server was selected")
	}

	s.updProxyRest.Start()
	if _, err := s.SetPower(ctx, &pb.SetPowerRequest{On: false}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	if s.updProxyRest.Resting() {
		t.Fatal("update requests still start directly after Xray started again")
	}
}
