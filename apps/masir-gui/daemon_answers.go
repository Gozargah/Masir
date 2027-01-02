package main

import (
	"context"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The status stream only speaks when something changes, so a daemon that hangs looks like
// one with nothing to say. While the panel is open the app therefore asks for the status now
// and then, and says so when no answer comes: what it shows could be old.

// daemonState is how the daemon answers. That it is gone is app.reachable's to say.
type daemonState int

const (
	daemonAnswers daemonState = iota
	// daemonBusy: a change is being applied, and requests wait for it.
	daemonBusy
	// daemonSilent: it takes no request at all.
	daemonSilent
)

// Tests shorten these.
var (
	answersEvery = limits.Action // between two questions while it answers
	answersRetry = time.Second   // and while it doesn't
	// versionLimit bounds the request that tells a busy daemon from a silent one. The
	// daemon answers it without waiting for a change, so this can be short.
	versionLimit = 2 * time.Second
)

// watchAnswers asks at once, and then for as long as the panel is open.
func (a *app) watchAnswers() {
	a.stopAnswers()
	ctx, cancel := context.WithCancel(context.Background())
	a.answersCancel = cancel
	a.async(func() {
		for ctx.Err() == nil {
			state := a.askDaemon(ctx)
			a.post(func() {
				if ctx.Err() == nil {
					a.setDaemonState(state)
				}
			})
			wait := answersEvery
			if state != daemonAnswers {
				wait = answersRetry
			}
			select {
			case <-ctx.Done():
			case <-a.answersNow:
			case <-time.After(wait):
			}
		}
	})
}

func (a *app) stopAnswers() {
	if a.answersCancel != nil {
		a.answersCancel()
		a.answersCancel = nil
	}
	a.daemonState = daemonAnswers // the next open asks again
}

// askDaemon asks for the status, and when none comes in time finds out why. An error is an
// answer too: what is wrong then is the watch's to notice.
func (a *app) askDaemon(parent context.Context) daemonState {
	ctx, cancel := context.WithTimeout(parent, readLimit)
	defer cancel()
	if _, err := a.d.GetStatus(ctx, &pb.GetStatusRequest{}); err == nil || ctx.Err() == nil || parent.Err() != nil {
		return daemonAnswers
	}
	return a.busyOrSilent(parent)
}

// busyOrSilent judges a daemon that didn't answer a read in time.
func (a *app) busyOrSilent(parent context.Context) daemonState {
	ctx, cancel := context.WithTimeout(parent, versionLimit)
	defer cancel()
	if _, err := a.d.GetXrayVersion(ctx, &pb.GetXrayVersionRequest{}); err != nil && ctx.Err() != nil {
		return daemonSilent
	}
	return daemonBusy
}

// setDaemonState shows how the daemon answers. Lists that couldn't be loaded are loaded
// once it does again, or wait with everything else while it is busy.
func (a *app) setDaemonState(state daemonState) {
	if a.daemonState != state {
		a.daemonState = state
		a.refreshStatus()
	}
	// No revision is known after a list failed; a daemon too old to report one is left alone.
	if state != daemonSilent && a.reachable && a.refreshRev == 0 && a.status.GetRevision() != 0 && !a.listsLoading {
		a.refreshRev = a.status.Revision
		a.refreshLists()
	}
}

// lateRead finds out, off the main thread, why a read of the lists ran out of time, and
// shows it while the panel is open, until the daemon answers again.
func (a *app) lateRead(refresh uint64) daemonState {
	state := a.busyOrSilent(context.Background())
	a.post(func() {
		if refresh != a.listRefresh || !a.reachable || a.isPanelHidden() {
			return
		}
		a.setDaemonState(state)
		select {
		case a.answersNow <- struct{}{}:
		default:
		}
	})
	return state
}

// listsAgain reads the lists again after a read that waited behind a change and ran out of
// time, as long as somebody is there to see them. Busy isn't failed.
func (a *app) listsAgain(refresh uint64) (again bool) {
	if a.lateRead(refresh) != daemonBusy {
		return false
	}
	a.post(func() {
		if again = refresh == a.listRefresh && a.reachable && !a.isPanelHidden(); again {
			a.refreshLists()
		}
	})
	return again
}
