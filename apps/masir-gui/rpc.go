package main

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func isConnectionDrop(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.Unavailable && strings.Contains(st.Message(), "connection error")
}

const (
	rpcAttempts  = 3
	rpcRetryWait = 50 * time.Millisecond
)

// followChange is the context of a change made through callRPC, which has no app to ask; main
// sets it to the app's own (app.followed).
var followChange = func() (context.Context, func()) { return context.WithCancel(context.Background()) }

// callRPC is one call with the limit of its kind, which all its attempts share. A change the
// daemon applies has none (see client.Applies). A call that may take longer, as one that
// fetches, sets its own deadline and goes through callRPCContext.
func callRPC[T any](call func(context.Context) (T, error)) (T, error) {
	var reply T
	if client.Applies(reply) {
		ctx, done := followChange()
		defer done()
		return callRPCContext(ctx, call)
	}
	ctx, cancel := context.WithTimeout(context.Background(), callLimit(reply))
	defer cancel()
	res, err := callRPCContext(ctx, call)
	if err != nil && ctx.Err() != nil {
		err = client.Busy() // this limit ran out, and not one of the daemon's
	}
	return res, err
}

// Limits of callRPC; tests shorten them.
var (
	readLimit   = limits.Local
	actionLimit = limits.Action
)

// callLimit is how long a call that answers with reply, which may be a nil pointer, may take.
func callLimit(reply any) time.Duration {
	switch reply.(type) {
	case *pb.CheckUpdateResponse:
		return rpcTimeout // it asks the release feed
	case *pb.GetConfigShareLinkResponse:
		return actionLimit // the daemon gives itself 15 seconds to write the link
	}
	if m, ok := reply.(proto.Message); ok {
		name := string(m.ProtoReflect().Descriptor().Name())
		if strings.HasPrefix(name, "Get") || strings.HasPrefix(name, "List") {
			return readLimit
		}
	}
	return actionLimit
}

// callRPCContext shares the caller's deadline across all attempts.
func callRPCContext[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	return retryRPC(ctx, func() (T, error) { return call(ctx) })
}

func retryRPC[T any](ctx context.Context, call func() (T, error)) (T, error) {
	var zero T

	for attempt := 0; attempt < rpcAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		value, err := call()

		if err == nil {
			return value, nil
		}
		if status.Code(err) != codes.Unavailable || attempt == rpcAttempts-1 {
			return zero, err
		}

		timer := time.NewTimer(rpcRetryWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-timer.C:
		}
	}

	return zero, nil
}
