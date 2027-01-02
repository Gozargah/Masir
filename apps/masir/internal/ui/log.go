package ui

import (
	"fmt"
	"os"
	"strings"

	"github.com/orochaa/go-clack/prompts/symbols"
	pc "github.com/orochaa/go-clack/third_party/picocolors"
	"golang.org/x/term"
)

// styled is on when stdout is a terminal. Off, output is plain lines that scripts and
// pipes can read: no rail or symbols, and warnings and errors on stderr.
var styled = term.IsTerminal(int(os.Stdout.Fd()))

// animated is on when lines can also be redrawn in place, which a dumb terminal can't.
var animated = styled && os.Getenv("TERM") != "dumb"

// Animated reports whether a spinner draws, and so shows a Message.
func Animated() bool { return animated }

// railWidth is the rail or symbol before a line of text, with its spaces.
const railWidth = 3

// Colors, re-exported so commands need one import for the whole look.
var (
	Bold    = pc.Bold
	Dim     = pc.Dim
	Gray    = pc.Gray
	Red     = pc.Red
	Green   = pc.Green
	Yellow  = pc.Yellow
	Blue    = pc.Blue
	Cyan    = pc.Cyan
	Magenta = pc.Magenta
)

// Each log line sits on clack's rail: a gray "│", then "<symbol>  message"; further
// lines continue on the rail.
func logLine(symbol, msg string) {
	msg = Wrap(msg, TermWidth()-railWidth-1)
	bar := Gray(symbols.BAR)
	var b strings.Builder
	b.WriteString(bar)
	b.WriteByte('\n')
	first, rest, hasRest := strings.Cut(msg, "\n")
	b.WriteString(symbol)
	b.WriteString("  ")
	b.WriteString(first)
	b.WriteByte('\n')
	for hasRest {
		var l string
		l, rest, hasRest = strings.Cut(rest, "\n")
		b.WriteString(bar)
		b.WriteString("  ")
		b.WriteString(l)
		b.WriteByte('\n')
	}
	os.Stdout.WriteString(b.String())
}

func Info(msg string)    { log(Blue(symbols.INFO), msg, os.Stdout, "") }
func Success(msg string) { log(Green(symbols.SUCCESS), msg, os.Stdout, "") }
func Step(msg string)    { log(Green(symbols.STEP_SUBMIT), msg, os.Stdout, "") }
func Warn(msg string)    { log(Yellow(symbols.WARN), msg, os.Stderr, "warning: ") }

// Error messages are raw text, often carrying a name from a subscription, so Error
// puts them in display order itself.
func Error(msg string) { log(Red(symbols.ERROR), Visual(msg), os.Stderr, "error: ") }

// Problem prints a failure with a next step on the rail below it.
func Problem(msg, hint string) {
	Error(msg)
	if hint == "" {
		return
	}
	if styled {
		Message(Dim(hint))
		return
	}
	fmt.Fprintln(os.Stderr, hint)
}

func log(symbol, msg string, plain *os.File, prefix string) {
	if !styled {
		fmt.Fprintln(plain, prefix+msg)
		return
	}
	logLine(symbol, msg)
}

// Command prints a line exactly as given, so it can be copied without rail characters
// or colors.
func Command(cmd string) {
	fmt.Println(cmd)
}

// gap separates blocks of text when there is no rail to do it: a blank line, but only
// outside a terminal.
func gap(plain *os.File) {
	if !styled {
		fmt.Fprintln(plain)
	}
}

// FailureBody prints what follows a failure's headline: details, what to do, and a last
// line. Any of them may be empty. Like Error, it leaves stdout alone outside a terminal:
// that is where the answer would have been, and a script may be reading it.
func FailureBody(details, text string, commands []string, note string) {
	if details != "" {
		gap(os.Stderr)
		message(Visual(details), os.Stderr)
	}
	if text != "" || len(commands) > 0 {
		gap(os.Stderr)
		advise(text, commands, os.Stderr)
	}
	if note != "" {
		gap(os.Stderr)
		message(Dim(note), os.Stderr)
	}
}

// Advise prints what to do about a problem: a sentence on the rail, then each command
// alone on its own line, without the rail or colors, so selecting the line copies exactly
// the command. The sentence should end with a colon when commands follow.
func Advise(text string, commands []string) { advise(text, commands, os.Stdout) }

func advise(text string, commands []string, plain *os.File) {
	if text != "" {
		message(text, plain)
	}
	out, indent := plain, "  "
	if styled {
		out, indent = os.Stdout, "   " // under the text on the rail
	}
	for _, c := range commands {
		fmt.Fprintln(out, indent+c)
	}
}

// Message prints lines on the rail without a symbol.
func Message(msg string) { message(msg, os.Stdout) }

func message(msg string, plain *os.File) {
	if !styled {
		fmt.Fprintln(plain, msg)
		return
	}
	bar := Gray(symbols.BAR)
	var b strings.Builder
	b.WriteString(bar)
	b.WriteByte('\n')
	for l := range strings.SplitSeq(Wrap(msg, TermWidth()-railWidth-1), "\n") {
		b.WriteString(bar)
		b.WriteString("  ")
		b.WriteString(l)
		b.WriteByte('\n')
	}
	os.Stdout.WriteString(b.String())
}

func Intro(title string) {
	if !styled {
		return
	}
	fmt.Printf("%s  %s\n", Gray(symbols.BAR_START), title)
}

func Outro(msg string) {
	if !styled {
		return
	}
	fmt.Printf("%s\n%s  %s\n\n", Gray(symbols.BAR), Gray(symbols.BAR_END), msg)
}

// Note draws clack's titled box. When it wouldn't fit the terminal, it falls back to
// lines on the rail, which never wrap into a broken box.
func Note(msg, title string) {
	lines := strings.Split(msg, "\n")
	if !styled {
		fmt.Println(title + ":")
		for _, l := range lines {
			fmt.Println("  " + l)
		}
		return
	}
	inner := Width(title)
	for _, l := range lines {
		inner = max(inner, Width(l))
	}
	inner += 2
	bar := Gray(symbols.BAR)
	if inner+4 > TermWidth() {
		lines = strings.Split(Wrap(msg, TermWidth()-railWidth-1), "\n")
		var b strings.Builder
		b.WriteString(bar + "\n")
		b.WriteString(Green(symbols.STEP_SUBMIT) + "  " + title + "\n")
		for _, l := range lines {
			b.WriteString(bar + "  " + l + "\n")
		}
		os.Stdout.WriteString(b.String())
		return
	}

	var b strings.Builder
	b.WriteString(bar + "\n")
	b.WriteString(Green(symbols.STEP_SUBMIT) + "  " + title + " " +
		Gray(strings.Repeat(symbols.BAR_H, max(inner-Width(title)-1, 1))+symbols.CORNER_TOP_RIGHT) + "\n")
	empty := bar + strings.Repeat(" ", inner+2) + bar + "\n"
	b.WriteString(empty)
	for _, l := range lines {
		b.WriteString(bar + "  " + Pad(l, inner) + bar + "\n")
	}
	b.WriteString(empty)
	b.WriteString(Gray(symbols.CONNECT_LEFT+strings.Repeat(symbols.BAR_H, inner+2)+symbols.CORNER_BOTTOM_RIGHT) + "\n")
	os.Stdout.WriteString(b.String())
}

// Tree renders "label: value" pairs as ├─ / └─ branches, padded so values line up.
// A value may span lines; continuation lines line up under the first.
func Tree(rows [][2]string) string {
	if styled {
		return tree(rows, TermWidth()-treeMargin)
	}
	return tree(rows, 0)
}

// treeMargin is what callers put before a tree: a rail, or an indent.
const treeMargin = 4

// tree is Tree in w columns; 0 never wraps.
func tree(rows [][2]string, w0 int) string {
	widths := make([]int, len(rows))
	w := 0
	for i, r := range rows {
		widths[i] = Width(r[0])
		w = max(w, widths[i])
	}
	midBranch := Dim("├─")
	endBranch := Dim("└─")
	var lines []string
	for i, r := range rows {
		branch := midBranch
		if i == len(rows)-1 {
			branch = endBranch
		}
		var b strings.Builder
		b.WriteString(branch)
		b.WriteByte(' ')
		indent := 3
		if r[0] != "" {
			b.WriteString(r[0])
			b.WriteByte(':')
			if pad := w - widths[i]; pad > 0 {
				b.WriteString(strings.Repeat(" ", pad))
				indent += pad
			}
			b.WriteByte(' ')
			indent += widths[i] + 1 + 1
		}
		value := strings.Split(r[1], "\n")
		// Values that would be a few words wide read worse wrapped than cut by the terminal.
		if room := w0 - indent; w0 > 0 && room >= 20 {
			value = strings.Split(Wrap(r[1], room), "\n")
		}
		b.WriteString(value[0])
		lines = append(lines, b.String())
		for _, extra := range value[1:] {
			lines = append(lines, strings.Repeat(" ", indent)+extra)
		}
	}
	return strings.Join(lines, "\n")
}

// Styled reports whether output is a terminal, where masir draws clack's look.
func Styled() bool { return styled }
