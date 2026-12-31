package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	servers := func(b string) string {
		tagged := func(name, host string) string {
			return strings.Replace(trojan(host), `{"protocol"`, fmt.Sprintf(`{"tag":%q,"protocol"`, name), 1)
		}
		return "[" + tagged("A", "a.example.com") + "," + tagged("B", b) + "]"
	}
	var body atomic.Value
	body.Store(servers("b.example.com"))
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body.Load().(string))) }))
	defer provider.Close()
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: provider.URL})
	if err != nil {
		t.Fatal(err)
	}
	sub, ids := added.Subscription.Id, map[string]string{}
	got, err := s.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: sub})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got.Configs {
		ids[c.Name] = c.Id
	}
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

	// The provider moves B to another address. It is the same server in the list, and
	// another proxy.
	s.updProxyRest.Start()
	body.Store(servers("b2.example.com"))
	if _, err := s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: sub}); err != nil {
		t.Fatal(err)
	}
	if active, err := s.subs.Active(); err != nil || active.ConfigID != ids["B"] || !strings.Contains(string(active.Outbound), "b2.example.com") {
		t.Fatalf("selection = %s %s, %v; want B at its new address", active.ConfigID, active.Outbound, err)
	}
	if s.updProxyRest.Resting() {
		t.Fatal("update requests still start directly after the selected server's settings changed")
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
