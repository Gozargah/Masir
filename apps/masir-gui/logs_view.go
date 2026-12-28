package main

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// logsHeight is fixed, as the page's list scrolls whatever is in it.
const logsHeight = 520

// logsView shows what the daemon logged lately and follows it. The log has a page of its
// own rather than a part of Troubleshooting: a list only makes the rows in view when it
// scrolls itself, and one inside a page that scrolls too would fight it for the wheel.
func (a *app) logsView(p palette) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pageInset)).Children(func() {
		a.pageHeader(p, "Recent Logs")
		filter := ui.NewSignal(0)
		if a.logs.problems {
			filter.Set(1)
		}
		slide := ui.AnimateTo(func() float32 { return float32(filter.Get()) }, appMotion(motionDuration))
		segmented("log-filter", []string{"All", "Warnings & Errors"}, filter, p, slide.Get, func(i int) {
			a.logs.problems = i == 1
			bump(a.uiLogs)
		})
		card := ui.Column().Label("Log").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Margin(tw(2.5), 0, 0), style.Radius(cardRadius), style.Background(p.card),
			style.BorderWidth(1), style.BorderColor(p.borderDefault), style.Overflow(style.Clip))
		card.Children(func() {
			// New lines reach the list through its items, so nothing here is built again
			// for them. The other filter gets a list of its own, which starts at its end.
			ui.DynamicOn(a.logContent, func(c logContent) {
				if c.empty != (logEmpty{}) {
					a.logEmptyView(p, c.empty)
					return
				}
				a.logList(p)
			})
		})
		ui.DynamicOn(a.logNote, func(note string) {
			label(note, sizeMicro, 13, 400, p.muted).Style(style.TextAlign(style.Center), style.Padding(tw(2), tw(1), tw(2.5)), style.NoShrink(true))
		})
		ui.DynamicOn(func() bool { a.uiLogs.Get(); return len(a.logs.shown()) > 0 }, func(any bool) {
			copyButtonFor("Copy Log", a.logText, func(icon *ui.SVG, title string) ui.Element {
				return designButton("copy-log", title, true, !any, false, p, inputHeight, sizeSubhead, 12, inputRadius)
			})
		})
	})
}

// logContent is what the card holds: the list of a filter, or why there is none.
type logContent struct {
	problems bool
	empty    logEmpty
}

type logEmpty struct {
	title, hint string
	busy        bool
}

func (a *app) logContent() logContent {
	a.uiLogs.Get()
	a.uiStatus.Get()
	st := &a.logs
	c := logContent{problems: st.problems}
	switch {
	case len(st.shown()) > 0:
	case len(st.lines.all) > 0:
		c.empty = logEmpty{title: "No warnings or errors", hint: "Masir logged none lately."}
	case !a.reachable:
		c.empty = logEmpty{title: "No log to show", hint: "Masir's background service is not running. Its log shows here when it's back."}
	case st.phase == logFailed:
		c.empty = logEmpty{title: "Couldn't read the log", hint: "Masir keeps trying."}
	case st.phase == logReading:
		c.empty = logEmpty{title: "Reading the log…", busy: true}
	case !a.status.GetSettings().GetPower():
		c.empty = logEmpty{title: "Nothing logged yet", hint: "Masir is off. Turn it on, and what it does shows here."}
	default:
		c.empty = logEmpty{title: "Nothing logged yet", hint: "What Masir does shows here as it happens."}
	}
	return c
}

// logNote says what the lines leave out, or that no more will come. Both fit one line, so
// the log keeps its height.
func (a *app) logNote() string {
	a.uiLogs.Get()
	a.uiStatus.Get()
	if !a.reachable && len(a.logs.lines.all) > 0 {
		return "The service stopped. These are its last lines."
	}
	return "Addresses, links and server names are left out."
}

func (a *app) logEmptyView(p palette, e logEmpty) {
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(tw(1)), style.Padding(tw(6))).Children(func() {
		if e.busy {
			ui.Spinner().Style(style.Width(14), style.Height(14), style.Margin(0, 0, tw(1)))
		}
		label(e.title, sizeSubhead, 16, 600, p.text)
		if e.hint != "" {
			label(e.hint, sizeCaption, 15, 400, p.muted).Style(style.TextAlign(style.Center))
		}
	})
}

func (a *app) logList(p palette) {
	list := ui.List(func() []*logLine {
		a.uiLogs.Get()
		return a.logs.shown()
	}, func(l *logLine) *logLine { return l }, func(l *logLine, _ ui.ListRow) { logRow(p, l) }).
		FollowEnd().EstimatedRowHeight(38).Label("Log lines")
	list.Style(style.Grow(1), style.Basis(0), style.MinHeight(0))
	// Back to the newest line, once the person has scrolled away from it.
	ui.DynamicOn(list.AtEnd, func(end bool) {
		if end {
			return
		}
		ui.ButtonBase().Key("log-newest").Label("Newest").Style(style.Position(style.Absolute), style.Bottom(tw(2)), style.Right(tw(2.5)), style.Height(24), style.Padding(0, tw(2.5)), style.Gap(tw(1)),
			style.Radius(12), style.Align(style.Center), style.Cursor(style.CursorPointer), style.Background(p.popup), style.BorderWidth(1), style.BorderColor(p.borderDefault),
			style.Shadow(style.BoxShadow{Y: 1, Blur: 4, Color: style.RGBA(0, 0, 0, 0.2)})).Children(func() {
			ui.Icon(iconChevronDown).Style(style.FontSize(12), style.TextColor(p.muted))
			label("Newest", sizeCaption, 15, 500, p.text)
		}).OnClick(list.ScrollToEnd)
	})
}

// logRow is one line of the log: when, how serious, and what.
func logRow(p palette, l *logLine) {
	fg, bg := p.tertiary, style.Transparent
	switch l.level {
	case logWarning:
		fg, bg = p.degraded, p.degradedSurface
	case logError:
		fg, bg = p.errorC, p.errorSurface
	}
	ui.Column().Style(style.Padding(tw(1.25), tw(3)), style.Background(bg)).Children(func() {
		ui.Spans([]ui.Span{
			{Text: l.clock + "  ", Style: style.TextColor(p.muted)},
			{Text: l.level.String() + "  ", Style: style.Of(style.TextColor(fg), style.FontWeight(600))},
			{Text: l.text},
		}).Style(style.FontSize(sizeCaption), style.FixedLineHeight(15), style.TextColor(p.text), style.FontFeatures("tnum")).Selectable()
	})
}

// logsSection is the way in from Troubleshooting.
func (a *app) logsSection(p palette) {
	titled(p, "LOGS", nil, func() {
		cardBox(p, func() {
			ui.Column().Key("logs").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(tw(2))).Children(func() {
					label("Recent Logs", sizeSubhead, 18, 500, p.text)
					thinButton("open-logs", "Show Logs", false, false, false, p).OnClick(func() {
						defer a.refreshUI()
						a.openLogs()
					})
				})
				label("What Masir and Xray did lately, to read or to copy when asking for help.", sizeCaption, 14.85, 400, p.muted)
			})
		})
	})
}
