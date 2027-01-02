package main

import (
	"context"
	"sync"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// stillWorkingAfter is how long a change may take before masir says that it waits; tests
// shorten it.
var stillWorkingAfter = limits.Action

const (
	stillWorking   = "The masir daemon is still working on this. Ctrl-C stops waiting for it."
	stoppedWaiting = "Stopped waiting. The masir daemon may still apply this change; `masir status` shows what runs."
)

// patience is one person's wait for the daemon, however many calls it takes: what masir says
// about a long wait, it says once.
type patience struct {
	mu    sync.Mutex
	since time.Time
	said  bool
}

// commandPatience is the wait of a command that makes several calls; nil outside one. Calls
// that have none each start their own.
var commandPatience *patience

// oneWait makes the calls until end one wait.
func oneWait() (end func()) {
	before := commandPatience
	commandPatience = &patience{since: time.Now()}
	return func() { commandPatience = before }
}

// answered starts the wait again, after a question that the person took their time over.
func (p *patience) answered() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.since = time.Now()
}

func (p *patience) say() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.said || appCtx.Err() != nil {
		return
	}
	p.said = true
	besideSpinner(stillWorking)
}

// besideSpinner prints a line without a running spinner drawing over it.
func besideSpinner(msg string) {
	resume := ui.PauseSpinner()
	ui.Info(msg)
	resume()
}

// changeCtx is the context of a change that the daemon applies (see client.Applies), for a
// command that may print. Call done with its answer.
func changeCtx() (ctx context.Context, done func(err error)) {
	p := commandPatience
	if p == nil {
		p = &patience{since: time.Now()}
	}
	p.mu.Lock()
	timer := time.AfterFunc(max(0, stillWorkingAfter-time.Since(p.since)), p.say)
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(appCtx)
	return ctx, func(err error) {
		timer.Stop()
		cancel()
		if err != nil && appCtx.Err() != nil {
			besideSpinner(stoppedWaiting)
		}
	}
}

// callContext is the context of one call that answers with a T. Only a command that may
// print says how a long change goes: with --json, both outputs belong to the program.
func callContext[T any](says bool) (ctx context.Context, done func(err error)) {
	var reply T
	switch {
	case !client.Applies(reply):
		ctx, cancel := rpc()
		return ctx, func(error) { cancel() }
	case says:
		return changeCtx()
	}
	ctx, cancel := context.WithCancel(appCtx)
	return ctx, func(error) { cancel() }
}
