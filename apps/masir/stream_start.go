package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// streamStartLimit bounds what a stream of the daemon's has to bring at once: its first answer,
// or the whole of a history. What is followed afterwards has no limit. Tests shorten it.
var streamStartLimit = limits.Local

var errDaemonSilent = &userError{
	headline: "The daemon didn't answer.",
	advice:   advice{"It may be busy. If it stays like this, look at its log or restart it:", []string{"masir logs", "masir daemon restart"}},
}

// startStreamWithin returns a context for a stream whose start is bounded: it ends, with
// errDaemonSilent as its cause, unless started is called within streamStartLimit. started
// reports whether the limit passed first, also after cancel.
func startStreamWithin(parent context.Context) (ctx context.Context, started func() error, cancel func()) {
	ctx, end := context.WithCancelCause(parent)
	var late atomic.Bool
	var settled sync.Once // by the answer, the limit or the caller, whichever is first
	t := time.AfterFunc(streamStartLimit, func() {
		settled.Do(func() {
			late.Store(true)
			end(errDaemonSilent)
		})
	})
	settle := func() {
		settled.Do(func() {})
		t.Stop()
	}
	started = func() error {
		settle()
		if late.Load() {
			return errDaemonSilent
		}
		return nil
	}
	return ctx, started, func() { settle(); end(nil) }
}

// firstUpdate reads the job that WatchUpdate sends first, within the limit. cancel ends the
// stream, which is for the caller to follow or to leave.
func firstUpdate(c pb.DaemonServiceClient, target pb.UpdateTarget) (stream pb.DaemonService_WatchUpdateClient, res *pb.WatchUpdateResponse, cancel func(), err error) {
	ctx, started, cancel := startStreamWithin(appCtx)
	stream, err = c.WatchUpdate(ctx, &pb.WatchUpdateRequest{Target: target})
	if err == nil {
		res, err = stream.Recv()
	}
	if silent := started(); silent != nil && appCtx.Err() == nil {
		err = silent
	}
	return stream, res, cancel, err
}

// readAgain is a stream whose first message was read already: it says it once more, and then
// goes on with the stream.
type readAgain struct {
	pb.DaemonService_WatchUpdateClient
	res  *pb.WatchUpdateResponse
	err  error
	said bool
}

func (s *readAgain) Recv() (*pb.WatchUpdateResponse, error) {
	if !s.said {
		s.said = true
		return s.res, s.err
	}
	return s.DaemonService_WatchUpdateClient.Recv()
}
