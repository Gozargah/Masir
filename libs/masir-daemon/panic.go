package daemon

import (
	"context"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/server"
)

// panicGrace bounds everything between a handler's panic and the end of the process:
// recording it, closing Xray and ending the other calls.
const panicGrace = 10 * time.Second

// panicGuard turns a panic in an RPC handler into the end of the daemon. gRPC runs each
// handler on its own goroutine, where a panic would end the process with nothing recorded.
// Answering with an error and carrying on is no better: the handler may have left a lock
// held or the state half changed. So the panic is recorded and the daemon stops with an
// error, which makes the service manager start it again. Work that goes on after its call
// was answered, and the scheduled refreshes, come here too: they take the same locks.
type panicGuard struct {
	daemon *server.Server
	failed chan error // the first panic, for serve
	once   sync.Once
	grace  time.Duration
	// lastWord is how long the deadline waits to say in the log that it is ending the
	// process. The log may be what is stuck.
	lastWord time.Duration
	exit     func() // ends the process when the cleanup doesn't
}

func newPanicGuard(daemon *server.Server) *panicGuard {
	return &panicGuard{daemon: daemon, failed: make(chan error, 1), grace: panicGrace, lastWord: time.Second, exit: func() { os.Exit(2) }}
}

func (g *panicGuard) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp, err = nil, g.fail(ctx, info.FullMethod, r)
		}
	}()
	return handler(ctx, req)
}

func (g *panicGuard) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = g.fail(ss.Context(), info.FullMethod, r)
		}
	}()
	return handler(srv, ss)
}

// background is fail for work that no call waits for.
func (g *panicGuard) background(ctx context.Context, where string, value any) {
	_ = g.fail(ctx, where, value)
}

// fail records the panic and tells serve to stop. It is called while recovering, so the
// stack still shows where the handler panicked. The caller of the RPC gets the error.
func (g *panicGuard) fail(ctx context.Context, method string, value any) error {
	g.once.Do(func() {
		// First of all, because recording can block too: the panic may have come from the
		// code that records.
		time.AfterFunc(g.grace, func() {
			// Recording holds the logger's lock for as long as its own line takes to
			// write, so the exit can't be made to wait for this one.
			said := make(chan struct{})
			go func() {
				log.Printf("still stopping %s after a panic; exiting anyway", g.grace)
				close(said)
			}()
			select {
			case <-said:
			case <-time.After(g.lastWord):
			}
			g.exit()
		})
		g.daemon.RecordPanic(ctx, method, value, debug.Stack())
		g.failed <- fmt.Errorf("panic in %s: %v", method, value)
	})
	return status.Error(codes.Internal, "the masir daemon hit a bug and is stopping")
}
