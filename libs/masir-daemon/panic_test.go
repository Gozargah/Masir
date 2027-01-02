package daemon

import (
	"context"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/server"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// panics is a service whose every call panics.
var panics = grpc.ServiceDesc{
	ServiceName: "masir.test.Panics",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{MethodName: "Unary", Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(emptypb.Empty)
		if err := dec(in); err != nil {
			return nil, err
		}
		return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/masir.test.Panics/Unary"},
			func(context.Context, any) (any, error) { panic("unary went wrong") })
	}}},
	Streams: []grpc.StreamDesc{{StreamName: "Stream", ServerStreams: true,
		Handler: func(any, grpc.ServerStream) error { panic("stream went wrong") }}},
}

// A panic in a handler, or in work that no call waits for, must end the daemon with an error, so that the service manager
// starts it again, and leave a record of what happened.
func TestAPanicIsRecordedAndStopsTheDaemon(t *testing.T) {
	t.Setenv("MASIR_POSTHOG_KEY", "phc_test")
	t.Setenv("MASIR_POSTHOG_HOST", "http://127.0.0.1:1") // idle: no server, so nothing is sent
	t.Setenv("MASIR_ANALYTICS", "on")
	t.Setenv("DO_NOT_TRACK", "")
	for name, call := range map[string]func(context.Context, *grpc.ClientConn, *panicGuard) error{
		"unary": func(ctx context.Context, conn *grpc.ClientConn, _ *panicGuard) error {
			return conn.Invoke(ctx, "/masir.test.Panics/Unary", &emptypb.Empty{}, &emptypb.Empty{})
		},
		"stream": func(ctx context.Context, conn *grpc.ClientConn, _ *panicGuard) error {
			st, err := conn.NewStream(ctx, &panics.Streams[0], "/masir.test.Panics/Stream")
			if err != nil {
				return err
			}
			return st.RecvMsg(&emptypb.Empty{})
		},
		"background": func(ctx context.Context, _ *grpc.ClientConn, guard *panicGuard) error {
			defer func() { guard.background(ctx, "work", recover()) }()
			panic("background went wrong")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dir := t.TempDir()
			if err := coreanalytics.MarkNoticeShown(dir); err != nil {
				t.Fatal(err)
			}
			xc := xray.New("")
			t.Cleanup(func() { xc.Close() })
			d := server.New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
			d.StartIdle()
			t.Cleanup(d.CloseAnalytics)
			if err := d.Boot(ctx, dir); err != nil {
				t.Fatal(err)
			}
			guard := newPanicGuard(d)
			guard.exit = func() {} // the test outlives the daemon
			srv := newGRPCServer(d, guard)
			srv.RegisterService(&panics, struct{}{})
			lis := bufconn.Listen(1 << 20)
			ended := make(chan error, 1)
			go func() {
				_, _, err := serve(ctx, d, guard, srv, lis)
				ended <- err
			}()

			conn, err := grpc.NewClient("passthrough:///bufnet",
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
				grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := call(ctx, conn, guard); name != "background" && status.Code(err) != codes.Internal {
				t.Errorf("the caller got %v, want Internal", err)
			}
			select {
			case err := <-ended:
				if err == nil || !strings.Contains(err.Error(), name+" went wrong") {
					t.Fatalf("serve returned %v, want the panic", err)
				}
			case <-ctx.Done():
				t.Fatal("the daemon went on serving after a panic")
			}

			rows, err := diagnostics.Recent(filepath.Join(dir, "masir-daemon.log"), 10)
			if err != nil || len(rows) == 0 || !strings.Contains(rows[len(rows)-1].Detail, "went wrong") {
				t.Errorf("diagnostics = %+v, %v", rows, err)
			}
			events, _ := filepath.Glob(filepath.Join(dir, "analytics", "outbox", "*.json"))
			recorded := false
			for _, e := range events {
				raw, _ := os.ReadFile(e)
				recorded = recorded || strings.Contains(string(raw), `"daemon_panic"`)
			}
			if !recorded {
				t.Errorf("no daemon_panic among %d events", len(events))
			}
		})
	}
}

// The handler may still hold a lock that the shutdown needs. The process ends anyway.
func TestAPanicEndsTheProcessWhenTheCleanupIsStuck(t *testing.T) {
	d := server.New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid()})
	exited := make(chan struct{})
	guard := newPanicGuard(d)
	guard.grace, guard.exit = 50*time.Millisecond, func() { close(exited) }
	// Nothing serves, so nothing reacts to the panic, as with a shutdown that is stuck.
	for range 2 { // a second panic on the way out changes nothing
		if _, err := guard.unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x"},
			func(context.Context, any) (any, error) { panic("boom") }); status.Code(err) != codes.Internal {
			t.Fatalf("err = %v, want Internal", err)
		}
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the process would have hung")
	}
}

// stuckWriter is an output that never takes a line, like a full pipe nobody reads.
type stuckWriter struct{ release chan struct{} }

func (w stuckWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

// Recording the panic writes to the log first. When that write never returns it holds the
// logger's lock, and the deadline must not wait for the same lock to say that it is ending.
func TestAPanicEndsTheProcessWhenTheLogIsStuck(t *testing.T) {
	w := stuckWriter{release: make(chan struct{})}
	old := log.Writer()
	log.SetOutput(w)
	t.Cleanup(func() {
		close(w.release)
		log.SetOutput(old)
	})
	d := server.New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid()})
	exited := make(chan struct{})
	guard := newPanicGuard(d)
	guard.grace, guard.lastWord, guard.exit = 50*time.Millisecond, 50*time.Millisecond, func() { close(exited) }
	go guard.unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x"},
		func(context.Context, any) (any, error) { panic("boom") })
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the process would have hung")
	}
}
