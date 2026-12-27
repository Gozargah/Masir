package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/orochaa/go-clack/prompts"
)

func TestAPausedSpinnerDrawsNothing(t *testing.T) {
	var buf bytes.Buffer
	out := &pausable{w: &buf}
	s := &Spinner{out: out, s: prompts.Spinner(prompts.SpinnerOptions{Output: out, IgnoreSignals: true, FrameInterval: time.Millisecond})}
	spinning.Store(s)
	t.Cleanup(func() { spinning.Store(nil) })
	s.s.Start("Connecting")
	time.Sleep(20 * time.Millisecond)

	resume := PauseSpinner()
	written := func() string {
		out.mu.Lock()
		defer out.mu.Unlock()
		return buf.String()
	}
	before := written()
	if !strings.Contains(before, "Connecting") || !strings.HasSuffix(before, "\x1b[J\x1b[?25h") {
		t.Fatalf("pausing must take the frame away and show the cursor: %q", before)
	}
	PauseSpinner()() // a prompt inside a prompt must not bring it back
	time.Sleep(20 * time.Millisecond)
	if after := written(); after != before {
		t.Fatalf("a paused spinner wrote %q", after[len(before):])
	}

	resume()
	time.Sleep(20 * time.Millisecond)
	s.Stop("Connected")
	if rest := written()[len(before):]; !strings.Contains(rest, "Connecting") || !strings.Contains(rest, "Connected") {
		t.Fatalf("the spinner didn't come back: %q", rest)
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
