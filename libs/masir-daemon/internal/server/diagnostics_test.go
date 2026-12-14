package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func TestLocalDiagnosticsWithoutAnalytics(t *testing.T) {
	s := newTestServer(t)
	s.initDiagnostics()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("masir-client", "gui"))
	invoke := func(method string, handler grpc.UnaryHandler) {
		t.Helper()
		_, err := s.UnaryInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: rpcMethodPrefix + method}, handler)
		if err == nil {
			t.Fatalf("%s succeeded unexpectedly", method)
		}
	}
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = w.Write([]byte("[" + trojan("one.example.com") + "]"))
			return
		}
		http.Error(w, "private", http.StatusForbidden)
	}))
	defer provider.Close()
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: provider.URL + "/?token=private"})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Subscription.Id
	invoke("UpdateSubscription", func(ctx context.Context, _ any) (any, error) {
		return s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: id})
	})
	sub, err := s.subs.Get(id)
	if err != nil || len(sub.Configs) != 1 || sub.LastError == "" {
		t.Fatalf("saved subscription: %v, %v", sub, err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s.state.Settings.ProxyPort = l.Addr().(*net.TCPAddr).Port
	invoke("SetPower", func(ctx context.Context, _ any) (any, error) { return s.SetPower(ctx, &pb.SetPowerRequest{On: true}) })
	invoke("CheckUpdate", func(ctx context.Context, _ any) (any, error) {
		return nil, errors.New(strings.Repeat("retry via proxy ", 50) + "\nhttps://example.com/token?secret=private final cause")
	})
	rows, err := diagnostics.Recent(s.diagnosticPath, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %v", rows, err)
	}
	for i, want := range []string{"403", "address already in use", "final cause"} {
		e := rows[i]
		if e.Source != "gui" || e.ID == "" || strings.Contains(e.Detail, "private") || !strings.Contains(strings.ToLower(e.Detail), want) {
			t.Fatalf("entry %d: %+v", i, e)
		}
	}
	restarted := &Server{dir: s.dir, logs: newHub()}
	restarted.initDiagnostics()
	stream := &fakeLogStream{ctx: ctx}
	if err := restarted.StreamLogs(&pb.StreamLogsRequest{MinLevel: "error"}, stream); err != nil || len(stream.sent) != 3 || !strings.Contains(stream.sent[2].Message, "final cause") {
		t.Fatalf("replayed %v, %v", stream.sent, err)
	}
}
