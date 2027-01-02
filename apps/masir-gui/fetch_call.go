package main

import (
	"context"
	"errors"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// fetchCall is a call to the daemon that the person can cancel. The daemon works under the
// call's context, so a cancelled one ends its download too.
type fetchCall struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// newFetchCall is for what the daemon ends by itself after limit. Waiting a little longer
// lets its own message through.
func newFetchCall(limit time.Duration) *fetchCall {
	ctx, cancel := context.WithTimeout(context.Background(), limit+limits.Grace)
	return &fetchCall{ctx, cancel}
}

// cancelled reports whether the person gave the call up. Ask it before the call's own end.
func (c *fetchCall) cancelled() bool { return errors.Is(c.ctx.Err(), context.Canceled) }

// outOfTime reports whether the daemon didn't answer at all, not even to say that the
// provider didn't.
func (c *fetchCall) outOfTime() bool { return errors.Is(c.ctx.Err(), context.DeadlineExceeded) }

// cancelImport gives up the subscription that is being added. The form stays as it is.
func (a *app) cancelImport() {
	if a.subCall == nil {
		return
	}
	a.subCall.cancel()
	a.subCall, a.subBusy = nil, false
}

// cancelSave gives up saving an edited subscription, which fetches a new address first.
func (a *app) cancelSave() {
	st := &a.subscriptionPage
	if st.call == nil {
		return
	}
	st.call.cancel()
	st.call, st.busy = nil, false
}

// cancelRefresh gives up a subscription's refresh. Its servers stay.
func (a *app) cancelRefresh(id string) {
	call := a.refreshCalls[id]
	if call == nil {
		return
	}
	call.cancel()
	delete(a.refreshCalls, id)
	delete(a.subscriptionRefreshing, id)
}
