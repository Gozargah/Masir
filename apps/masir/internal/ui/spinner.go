package ui

import (
	"sync/atomic"

	"github.com/orochaa/go-clack/prompts"
)

// Interrupted reports whether the person asked masir to stop, with Ctrl-C or a signal.
// main sets it.
var Interrupted = func() bool { return false }

var (
	cancelShown atomic.Bool
	spinning    atomic.Pointer[Spinner]
)

// Cancelled tells the user they quit, once: on the spinner that was running, or as a
// line of its own.
func Cancelled() {
	if s := spinning.Load(); s != nil {
		s.cancel()
	}
	if cancelShown.Swap(true) || !styled {
		return
	}
	Outro(Gray("Cancelled"))
}

// Spinner is clack's spinner on a terminal. When output is piped, or the terminal can't
// redraw a line, it prints only the outcome.
//
// It redraws its line all the time, so nothing else may write to the terminal while it
// runs, least of all a password prompt.
type Spinner struct {
	s     *prompts.SpinnerController
	ended atomic.Bool
}

func Spin(msg string) *Spinner {
	if !animated {
		return &Spinner{}
	}
	s := &Spinner{s: prompts.Spinner(prompts.SpinnerOptions{
		IgnoreSignals: true, // main ends the work, and Cancelled this spinner
		Fit:           func(frame string) string { return Truncate(frame, max(TermWidth()-1, 1)) },
	})}
	spinning.Store(s)
	s.s.Start(msg)
	return s
}

func (s *Spinner) Message(msg string) {
	if s.s != nil && !s.ended.Load() {
		s.s.Message(msg)
	}
}

// Stop ends with the green success symbol.
func (s *Spinner) Stop(msg string) {
	if s.s == nil {
		Step(msg)
		return
	}
	s.end(msg, 0)
}

// Fail ends with the red error symbol. Like Error, it puts msg in display order. Work
// that failed because the user quit reads as cancelled.
func (s *Spinner) Fail(msg string) {
	switch {
	case s.s == nil:
		if !Interrupted() {
			Error(msg)
		}
	case Interrupted():
		s.cancel()
	default:
		s.end(Red(Visual(msg)), 2)
	}
}

func (s *Spinner) cancel() {
	if s.end("Cancelled", 1) {
		cancelShown.Store(true)
	}
}

// end stops the spinner, and reports whether it was still running.
func (s *Spinner) end(msg string, code int) bool {
	if s.ended.Swap(true) {
		return false
	}
	spinning.CompareAndSwap(s, nil)
	s.s.Stop(msg, code)
	return true
}
