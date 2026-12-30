package ui

import (
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/orochaa/go-clack/prompts"
	"github.com/orochaa/go-clack/prompts/symbols"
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

// CancelSpinner ends the running spinner, if there is one, as cancelled. It is for a menu
// that goes on after a command the person quit; Cancelled can still speak later, unless
// masir itself was asked to stop: then the menu ends too, and this was its Cancelled.
func CancelSpinner() {
	s := spinning.Load()
	switch {
	case s == nil:
	case Interrupted():
		s.cancel()
	default:
		s.end("Cancelled", 1)
	}
}

// Spinner is clack's spinner on a terminal. When output is piped, or the terminal can't
// redraw a line, it prints only the outcome.
//
// It redraws its line all the time, so nothing else may write to the terminal while it
// runs, least of all a prompt: PauseSpinner makes room for one.
type Spinner struct {
	s     *prompts.SpinnerController
	out   *pausable
	ended atomic.Bool
}

// PauseSpinner takes the running spinner off the screen, if there is one, and returns what
// brings it back. It is for work that turns out to need an answer.
func PauseSpinner() (resume func()) {
	s := spinning.Load()
	if s == nil || !s.out.pause() {
		return func() {}
	}
	return s.out.resume
}

// pausable passes a spinner's frames on, except while it is paused.
type pausable struct {
	mu     sync.Mutex
	w      io.Writer
	paused bool
}

func (p *pausable) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		return len(b), nil
	}
	return p.w.Write(b)
}

func (p *pausable) pause() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		return false
	}
	p.paused = true
	_, _ = io.WriteString(p.w, "\r\x1b[J\x1b[?25h")
	return true
}

func (p *pausable) resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paused = false
	_, _ = io.WriteString(p.w, "\x1b[?25l")
}

func Spin(msg string) *Spinner {
	if !animated {
		return &Spinner{}
	}
	out := &pausable{w: os.Stdout}
	s := &Spinner{out: out, s: prompts.Spinner(prompts.SpinnerOptions{
		Output:        out,
		IgnoreSignals: true, // main ends the work, and Cancelled this spinner
		Fit:           fitFrames(TermWidth),
	})}
	spinning.Store(s)
	s.s.Start(msg)
	return s
}

// fitFrames returns what cuts each frame of one spinner to the terminal's width. When the
// terminal got narrower, the frame before has wrapped and only its last row was erased, so
// the rows above it go first.
func fitFrames(width func() int) func(string) string {
	var last drawn
	return func(frame string) string {
		w := width()
		rows := last.rows(w)
		frame = Truncate(frame, max(w-1, 1))
		last = drawnLines([]string{frame})
		if rows > 1 {
			return toFirstRow(rows) + "\x1b[J" + frame
		}
		return frame
	}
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

// Clear ends the spinner and leaves no line, for work whose outcome is told another way.
func (s *Spinner) Clear() {
	if s.s != nil && !s.ended.Load() {
		s.out.pause() // the last line goes nowhere
		s.end("", 0)
	}
}

func (s *Spinner) cancel() {
	if s.end("Cancelled", 1) {
		cancelShown.Store(true)
	}
}

// outcome wraps what a finished spinner or progress line says, keeping it on the rail.
func outcome(msg string) string {
	return strings.ReplaceAll(Wrap(msg, TermWidth()-railWidth), "\n", "\n"+Gray(symbols.BAR)+" ")
}

// end stops the spinner, and reports whether it was still running.
func (s *Spinner) end(msg string, code int) bool {
	if s.ended.Swap(true) {
		return false
	}
	spinning.CompareAndSwap(s, nil)
	s.s.Stop(outcome(msg), code)
	return true
}
