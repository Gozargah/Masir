package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/orochaa/go-clack/prompts"
)

func TestAClearedSpinnerLeavesNoLine(t *testing.T) {
	var buf bytes.Buffer
	out := &pausable{w: &buf}
	s := &Spinner{out: out, s: prompts.Spinner(prompts.SpinnerOptions{Output: out, IgnoreSignals: true})}
	spinning.Store(s)
	t.Cleanup(func() { spinning.Store(nil) })
	s.s.Start("Applying")
	s.Clear()
	s.Clear()
	(&Spinner{}).Clear() // when output is piped
	if got := buf.String(); !strings.HasSuffix(got, "\r\x1b[J\x1b[?25h") || spinning.Load() != nil {
		t.Errorf("it left %q", got)
	}
}

func TestAPausedSpinnerDrawsNothing(t *testing.T) {
	t.Setenv("CI", "") // there, go-clack draws a frame only when the message changes
	var buf bytes.Buffer
	out := &pausable{w: &buf}
	written := func() string {
		out.mu.Lock()
		defer out.mu.Unlock()
		return buf.String()
	}
	draws := func(after int) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.Contains(written()[after:], "Connecting"); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the spinner draws nothing: %q", written()[after:])
			}
		}
	}
	s := &Spinner{out: out, s: prompts.Spinner(prompts.SpinnerOptions{Output: out, IgnoreSignals: true, FrameInterval: time.Millisecond})}
	spinning.Store(s)
	t.Cleanup(func() { spinning.Store(nil) })
	s.s.Start("Connecting")
	draws(0)

	resume := PauseSpinner()
	before := written()
	if !strings.HasSuffix(before, "\x1b[J\x1b[?25h") {
		t.Fatalf("pausing must take the frame away and show the cursor: %q", before)
	}
	PauseSpinner()() // a prompt inside a prompt must not bring it back
	time.Sleep(50 * time.Millisecond)
	if after := written(); after != before {
		t.Fatalf("a paused spinner wrote %q", after[len(before):])
	}

	resume()
	draws(len(before))
	s.Stop("Connected")
	if rest := written()[len(before):]; !strings.Contains(rest, "Connected") {
		t.Fatalf("the outcome is missing: %q", rest)
	}
	PauseSpinner()() // nothing runs anymore
}

func TestFramesAreErasedAfterTheTerminalNarrows(t *testing.T) {
	width := 80
	fit := fitFrames(func() int { return width })
	long := strings.Repeat("x", 70)
	if got := fit(long); got != long {
		t.Fatalf("got %q", got)
	}
	width = 30
	got := fit(long) // 70 columns now take three rows; the cursor is on the last
	if want := "\r\x1b[2A\x1b[J"; !strings.HasPrefix(got, want) || Width(strings.TrimPrefix(got, want)) > 29 {
		t.Fatalf("got %q", got)
	}
	if got := fit(long); strings.Contains(got, "\x1b[2A") {
		t.Fatalf("nothing is left to erase: %q", got)
	}
}

// The menu ends the spinner of a command the person quit. After Ctrl-C the menu ends too,
// and main says Cancelled for it: the spinner has said it already.
func TestTheSpinnerEndedForTheMenuIsTheOneCancelled(t *testing.T) {
	for _, tc := range []struct {
		name        string
		interrupted bool
	}{
		{"a question was quit and the menu goes on", false},
		{"masir was asked to stop", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := Interrupted
			t.Cleanup(func() { Interrupted = old; cancelShown.Store(false); spinning.Store(nil) })
			Interrupted = func() bool { return tc.interrupted }
			var buf bytes.Buffer
			out := &pausable{w: &buf}
			s := &Spinner{out: out, s: prompts.Spinner(prompts.SpinnerOptions{Output: out, IgnoreSignals: true})}
			spinning.Store(s)
			s.s.Start("Connecting")

			CancelSpinner()
			out.mu.Lock()
			drawn := buf.String()
			out.mu.Unlock()
			if !strings.Contains(drawn, "Cancelled") || spinning.Load() != nil {
				t.Fatalf("the spinner still runs: %q", drawn)
			}
			if got := cancelShown.Load(); got != tc.interrupted {
				t.Errorf("Cancelled counts as said = %v, want %v", got, tc.interrupted)
			}
		})
	}
}
