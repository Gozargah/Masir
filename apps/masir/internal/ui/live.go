package ui

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// Live is a set of tree rows that each show a spinner until their result arrives,
// redrawn in place, so slow and fast checks report independently. A row can be a
// group heading instead of a result. Piped, it prints the finished rows once.
type Live struct {
	mu      sync.Mutex
	status  func(frame int) string // optional line above the rows
	labels  []string
	prefix  []string // shown before the spinner and the result, e.g. a config's name
	idle    []string // pending text, "testing" when empty
	header  []bool   // a group heading, drawn without a branch
	stack   []bool   // draw the value under its label, for narrow terminals
	hidden  []bool   // a row the caller dropped (a skipped check)
	results []string // "" while pending; may contain newlines
	frame   int
	drawn   drawn
	stop    chan struct{}
	done    chan struct{}
}

// LiveRow is one row: its label, and text shown before its spinner and result (a
// config's name, say). Header rows are headings for the rows below them, never
// given a result. Idle replaces "testing" while the row waits. Stack puts the
// value on the line below the label, for narrow terminals.
type LiveRow struct {
	Label, Prefix string
	Header        bool
	Idle          string
	Stack         bool
}

// NewLive is a live view with no status line.
func NewLive(rows ...LiveRow) *Live {
	return NewLiveWithStatus(nil, rows...)
}

// NewLiveWithStatus is NewLive with a line drawn above the rows and redrawn on
// the same clock, for an overall verdict that spins while work is pending.
// Use SpinnerFrame for its spinner, since frame advances with the view.
func NewLiveWithStatus(status func(frame int) string, rows ...LiveRow) *Live {
	l := &Live{
		status:  status,
		results: make([]string, len(rows)),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	for _, r := range rows {
		l.labels = append(l.labels, r.Label)
		l.prefix = append(l.prefix, r.Prefix)
		l.idle = append(l.idle, r.Idle)
		l.header = append(l.header, r.Header)
		l.stack = append(l.stack, r.Stack)
		l.hidden = append(l.hidden, false)
	}
	if !animated {
		close(l.done)
		return l
	}
	os.Stdout.WriteString("\x1b[?25l")
	l.draw()
	go func() {
		defer close(l.done)
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
				l.mu.Lock()
				l.frame++
				l.draw()
				l.mu.Unlock()
			}
		}
	}()
	return l
}

// SpinnerFrame returns the glyph the live view draws for a frame, for a status
// line that has to animate with it.
func SpinnerFrame(frame int) string {
	return spinFrames[frame%len(spinFrames)]
}

// Set gives row i its result. The text may span lines; continuation lines line up
// under the value.
func (l *Live) Set(i int, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i < 0 || i >= len(l.results) || l.header[i] {
		return
	}
	l.results[i] = text
	if animated {
		l.draw()
	}
}

// Hide drops row i, for a result the caller does not want to show (a skipped
// check without --verbose). Hidden rows are absent from piped output too.
func (l *Live) Hide(i int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i < 0 || i >= len(l.hidden) || l.header[i] {
		return
	}
	l.hidden[i] = true
	if animated {
		l.draw()
	}
}

// Stop draws the final rows; pending ones read as skipped.
func (l *Live) Stop() {
	if animated {
		close(l.stop)
		<-l.done
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.results {
		if !l.header[i] && l.results[i] == "" {
			l.results[i] = Dim("–")
		}
	}
	if animated {
		l.draw()
		os.Stdout.WriteString("\x1b[?25h\n")
		return
	}
	fmt.Println(strings.Join(l.render(), "\n"))
}

// render returns the finished lines, grouped under their headings. A group whose
// rows are all hidden takes its heading with it.
func (l *Live) render() []string {
	type group struct {
		heading string
		stacked bool
		rows    []int
	}
	var groups []group
	for i := range l.labels {
		if l.hidden[i] {
			continue
		}
		if l.header[i] {
			groups = append(groups, group{heading: l.labels[i]})
			continue
		}
		if len(groups) == 0 {
			groups = append(groups, group{})
		}
		g := &groups[len(groups)-1]
		if len(g.rows) == 0 {
			g.stacked = l.stack[i]
		}
		g.rows = append(g.rows, i)
	}
	var out []string
	if l.status != nil {
		if line := l.status(l.frame); line != "" {
			out = append(out, strings.Split(line, "\n")...)
		}
	}
	midBranch := Dim("├─")
	endBranch := Dim("└─")
	for _, g := range groups {
		if len(g.rows) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		if g.heading != "" {
			out = append(out, Bold(g.heading))
		}
		if g.stacked {
			for k, i := range g.rows {
				branch, cont := midBranch, "│  "
				if k == len(g.rows)-1 {
					branch, cont = endBranch, "   "
				}
				out = append(out, branch+" "+l.labels[i])
				for _, line := range strings.Split(l.value(i), "\n") {
					out = append(out, cont+line)
				}
			}
			continue
		}
		rows := make([][2]string, len(g.rows))
		for k, i := range g.rows {
			rows[k] = [2]string{l.labels[i], l.value(i)}
		}
		out = append(out, strings.Split(Tree(rows), "\n")...)
	}
	return out
}

// value is row i's text: its result, or its spinner while pending.
func (l *Live) value(i int) string {
	v := l.results[i]
	if v == "" {
		idle := l.idle[i]
		if idle == "" {
			idle = "testing"
		}
		v = Cyan(spinFrames[l.frame%len(spinFrames)]) + " " + Dim(idle)
	}
	if l.prefix[i] != "" {
		v = l.prefix[i] + "  " + v
	}
	return v
}

// draw expects l.mu held.
func (l *Live) draw() {
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	previous := l.drawn.rows(TermWidth())
	b.WriteString(toFirstRow(previous))
	lines := l.render()
	maxW := max(TermWidth()-1, 1)
	for i, line := range lines {
		line = Truncate(line, maxW)
		lines[i] = line
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
		b.WriteString("\x1b[K")
	}
	if previous > len(lines) {
		b.WriteString("\x1b[J")
	}
	b.WriteString("\x1b[?2026l")
	os.Stdout.WriteString(b.String())
	l.drawn = drawnLines(lines)
}
