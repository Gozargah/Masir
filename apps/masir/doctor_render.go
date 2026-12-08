package main

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
)

// doctorLayout turns the check list into the live view's rows: one heading per
// group, then its checks. rowOf maps a check's index to its row so results can be
// filled in as they land; titleWidth is its group's widest title, which decides
// where its values start and therefore how much room a detail line has.
type doctorLayout struct {
	rows       []ui.LiveRow
	rowOf      []int
	titleWidth []int
	stack      bool
}

func newDoctorLayout(checks []doctor.Check) doctorLayout {
	lay := doctorLayout{
		rowOf:      make([]int, len(checks)),
		titleWidth: make([]int, len(checks)),
		stack:      ui.TermWidth() < 70,
	}
	// Checks are not guaranteed to be contiguous by group (Linux platform
	// checks append to System and then Network again), so collect them by name
	// first. That keeps one heading per group and its checks in registration
	// order, as the old name-keyed report did.
	var order []string
	byGroup := make(map[string][]int)
	for i, c := range checks {
		g := c.Group
		if g == "" {
			g = "General"
		}
		if _, seen := byGroup[g]; !seen {
			order = append(order, g)
		}
		byGroup[g] = append(byGroup[g], i)
	}
	for _, g := range order {
		lay.rows = append(lay.rows, ui.LiveRow{Label: g, Header: true})
		width := 0
		for _, i := range byGroup[g] {
			width = max(width, ui.Width(checks[i].Title))
		}
		for _, i := range byGroup[g] {
			lay.rowOf[i] = len(lay.rows)
			lay.titleWidth[i] = width
			lay.rows = append(lay.rows, ui.LiveRow{Label: checks[i].Title, Idle: "checking", Stack: lay.stack})
		}
	}
	return lay
}

// doctorView keeps the live report and the counters its header and group
// headings need. Results arrive from RunChecks on one goroutine; the status line
// is read by the live view's clock goroutine, so the counters are atomic.
type doctorView struct {
	label  string
	layout doctorLayout
	live   *ui.Live
	total  int

	done     atomic.Int32
	passed   atomic.Int32
	problems atomic.Int32
	warnings atomic.Int32
}

func newDoctorView(label string, checks []doctor.Check) *doctorView {
	lay := newDoctorLayout(checks)
	v := &doctorView{
		label:  label,
		layout: lay,
		total:  len(checks),
	}
	v.live = ui.NewLiveWithStatus(v.statusLine, lay.rows...)
	return v
}

// statusLine is the top line's right-hand side: a spinner with progress while the
// checks run, then the verdict the old report only reached at the bottom.
func (v *doctorView) statusLine(frame int) string {
	var state string
	switch {
	case int(v.done.Load()) < v.total:
		state = ui.Cyan(ui.SpinnerFrame(frame)) + " " +
			ui.Dim(fmt.Sprintf("checking %d/%d", v.done.Load(), v.total))
	case v.problems.Load() > 0:
		state = ui.Red("✖ " + counted(int(v.problems.Load()), "problem"))
		if w := int(v.warnings.Load()); w > 0 {
			state += ui.Dim("  ·  " + counted(w, "warning"))
		}
	case v.warnings.Load() > 0:
		state = ui.Yellow("▲ " + counted(int(v.warnings.Load()), "warning"))
	case v.passed.Load() == 0:
		state = ui.Dim("– nothing to check")
	default:
		state = ui.Green("✔ Healthy")
	}
	return doctorHeaderLine(v.label, state)
}

// record fills in one result. The overall counters move first so the draw that
// follows shows the new progress.
func (v *doctorView) record(i int, r doctor.Result, verbose bool) {
	v.done.Add(1)
	switch r.State {
	case doctor.OK:
		v.passed.Add(1)
	case doctor.Fail:
		v.problems.Add(1)
	case doctor.Warn:
		v.warnings.Add(1)
	}

	if r.State == doctor.Skip && !verbose {
		v.live.Hide(v.layout.rowOf[i])
		return
	}
	v.live.Set(v.layout.rowOf[i], doctorResultText(r, v.layout.titleWidth[i], v.layout.stack))
}

// doctorHeaderLine keeps the overall state next to the title. A right-aligned
// column was too far from the checks to read as theirs.
func doctorHeaderLine(label, state string) string {
	left := ui.Bold("Masir Doctor") + "  " + ui.Dim(label+" · read-only")
	if state == "" {
		return left
	}
	return left + "  " + state
}

// doctorResultText is one check's finished row. A passing check uses its short
// summary so a clean report stays skimmable; warnings and failures keep the full
// sentence so the reason is never hidden behind a terse label. On a narrow
// terminal (stacked) the value sits below the title, so it gets the full width.
func doctorResultText(r doctor.Result, titleWidth int, stacked bool) string {
	// Values start after "├─ ", the padded title, and ": ". Keep a column free so
	// the live view never has to truncate a line.
	avail := max(24, ui.TermWidth()-(titleWidth+5)-1)
	if stacked {
		avail = max(24, ui.TermWidth()-4)
	}
	detailWidth := max(1, avail-2)

	mark, paint := ui.Dim("–"), ui.Dim
	switch r.State {
	case doctor.OK:
		mark, paint = ui.Green("✔"), func(s string) string { return s }
	case doctor.Warn:
		mark, paint = ui.Yellow("▲"), ui.Yellow
	case doctor.Fail:
		mark, paint = ui.Red("✖"), ui.Red
	}

	detail := r.Detail
	if r.State == doctor.OK && r.Summary != "" {
		detail = r.Summary
	}
	lines := wrapPlain(ui.Visual(detail), detailWidth)
	if len(lines) == 0 {
		lines = []string{""}
	}
	var b strings.Builder
	b.WriteString(mark)
	b.WriteString(" ")
	b.WriteString(paint(lines[0]))
	for _, line := range lines[1:] {
		b.WriteString("\n  ")
		b.WriteString(paint(line))
	}
	return b.String()
}

// printDoctorFixes is the prescription, after the live tree. Keeping it out of
// the check rows means fixes never reflow the report mid-run, never scroll away
// above a long list, and commands stand out from the prose.
func printDoctorFixes(reports []doctor.Report) {
	var bad []doctor.Report
	for _, r := range reports {
		if (r.State == doctor.Warn || r.State == doctor.Fail) && r.Fix != "" {
			bad = append(bad, r)
		}
	}
	if len(bad) == 0 {
		return
	}
	fmt.Printf("\n%s\n", ui.Bold("What to do"))
	width := max(24, ui.TermWidth()-6)
	for i, r := range bad {
		if i > 0 {
			fmt.Println()
		}
		mark := ui.Yellow("▲")
		if r.State == doctor.Fail {
			mark = ui.Red("✖")
		}
		fmt.Printf("  %s %s\n", mark, ui.Bold(r.Title))
		for _, line := range fixLines(r.Fix, width) {
			fmt.Printf("    %s\n", line)
		}
	}
}

// fixToken is one word of a fix. Commands live inside backticks; keeping them as
// tokens lets them stay on one line and be colored, while the prose wraps.
type fixToken struct {
	text  string
	code  bool
	space bool
}

func fixTokens(fix string) []fixToken {
	var tokens []fixToken
	space := false
	for i := 0; i < len(fix); {
		switch {
		case fix[i] == ' ' || fix[i] == '\n' || fix[i] == '\t':
			space = true
			i++
		case fix[i] == '`':
			end := strings.IndexByte(fix[i+1:], '`')
			if end < 0 {
				tokens = append(tokens, fixToken{text: fix[i:], space: space})
				return tokens
			}
			tokens = append(tokens, fixToken{text: fix[i+1 : i+1+end], code: true, space: space})
			space = false
			i += end + 2
		default:
			j := i
			for j < len(fix) && fix[j] != ' ' && fix[j] != '\n' && fix[j] != '\t' && fix[j] != '`' {
				j++
			}
			tokens = append(tokens, fixToken{text: fix[i:j], space: space})
			space = false
			i = j
		}
	}
	return tokens
}

// fixLines wraps a fix, breaking at word boundaries and never inside a command.
func fixLines(fix string, width int) []string {
	if width < 20 {
		width = 20
	}
	var lines []string
	var line strings.Builder
	lineWidth := 0
	for _, tok := range fixTokens(fix) {
		tw := ui.Width(tok.text)
		sep := tok.space && lineWidth > 0
		add := tw
		if sep {
			add++
		}
		if lineWidth > 0 && lineWidth+add > width {
			lines = append(lines, line.String())
			line.Reset()
			lineWidth = 0
			sep = false
		}
		if lineWidth > 0 && sep {
			line.WriteByte(' ')
			lineWidth++
		}
		if tok.code {
			line.WriteString(ui.Cyan(tok.text))
		} else {
			line.WriteString(tok.text)
		}
		lineWidth += tw
	}
	if line.Len() > 0 {
		lines = append(lines, line.String())
	}
	return lines
}

// printDoctorSummary is the verdict in masir status's words: quiet when everything
// passes, yellow for warnings, red for problems. The exit code stays a process
// detail; skipped checks are named so a bare count never looks like a hidden
// failure.
func printDoctorSummary(reports []doctor.Report, verbose bool) {
	problems, warnings, skipped, passed := 0, 0, 0, 0
	var skips []string
	for _, r := range reports {
		switch r.State {
		case doctor.Fail:
			problems++
		case doctor.Warn:
			warnings++
		case doctor.Skip:
			skipped++
			skips = append(skips, r.Title)
		default:
			passed++
		}
	}

	var line string
	switch {
	case problems > 0:
		line = ui.Red("✖") + " " + counted(problems, "problem")
		if warnings > 0 {
			line += ui.Dim(" · " + counted(warnings, "warning"))
		}
	case warnings > 0:
		line = ui.Yellow("▲") + " " + counted(warnings, "warning")
	case passed == 0:
		line = ui.Dim("– No checks ran.")
	default:
		line = ui.Green("✔") + " " + counted(passed, "check") + " passed"
	}
	if skipped > 0 && !verbose {
		line += ui.Dim(" · " + counted(skipped, "check") + " skipped")
		if len(skips) > 0 {
			names := skips
			if len(names) > 3 {
				names = append(names[:3:3], "…")
			}
			line += ui.Dim(" (" + strings.Join(names, ", ") + ")")
		}
	}
	fmt.Printf("\n%s\n\n", line)
}

// wrapPlain breaks text at word boundaries, never mid-word unless one word is
// wider than the line. Widths are terminal columns, so wide and right-to-left
// characters count the way they are drawn.
func wrapPlain(s string, width int) []string {
	if width < 20 {
		width = 20
	}
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case ui.Width(line)+1+ui.Width(word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}
