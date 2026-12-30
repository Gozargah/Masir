package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
)

// troubleshootingHeight is fixed: results land while the page is open, and a window
// that grew with each of them would move under the pointer. The page scrolls instead.
const troubleshootingHeight = 520

// troubleshootingView says why traffic isn't flowing and what to do about it.
func (a *app) troubleshootingView(p palette) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(pageInset, pageInset, 0), style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Troubleshooting")
		})
		ui.ScrollView().Key("troubleshooting-scroll").Label("Troubleshooting results").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).
			ScrollbarInsets(style.Pad(0, 2, 0)).Children(func() {
			// Each part of the page is a child of this column, so another one (such as
			// recent logs) only has to be added here.
			ui.Column().Style(style.Gap(tw(3)), style.Padding(0, pageInset, tw(2)), style.NoShrink(true)).Children(func() {
				a.checkSection(p)
			})
		})
		a.checkFooter(p)
	})
}

// checkKey is what the parts of the page that a single result doesn't change depend on.
type checkKey struct {
	run     uint64
	running bool
}

func (a *app) checkKey() checkKey {
	a.uiChecks.Get()
	return checkKey{a.checks.run, a.checks.running}
}

// checkSection is the verdict, what to do about each problem, and every check. The
// advice waits for the end of the run: put in as it lands, it would push the list
// around under the person reading it.
func (a *app) checkSection(p palette) {
	ui.DynamicOn(a.checkKey, func(k checkKey) {
		ui.Column().Style(style.Gap(tw(3)), style.NoShrink(true)).Children(func() {
			a.checkVerdict(p, k.running)
			if k.running {
				return
			}
			for _, state := range []doctor.State{doctor.Fail, doctor.Warn} {
				for i, r := range a.checks.results {
					if r != nil && r.State == state {
						a.checkProblem(p, a.checks.checks[i], r)
					}
				}
			}
		})
	})
	titled(p, "CHECKS", nil, func() {
		// Rows stay as they are through a run; each one waits for its own result.
		ui.DynamicOn(func() int { a.uiChecks.Get(); return len(a.checks.checks) }, func(n int) {
			cardBox(p, func() {
				for i := range n {
					if i > 0 {
						cardDivider(p)
					}
					a.checkRow(p, i)
				}
			})
		})
	})
}

func (a *app) checkVerdict(p palette, running bool) {
	c := ui.Current()
	st := &a.checks
	ui.Row().Label("Result").Style(style.Gap(tw(2.5)), style.Padding(0, tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		title, hint := "Checking…", ""
		icon, fg, bg := iconCheck, p.healthy, p.healthySurface
		if !running {
			title, hint = st.verdict()
			c.Announce(title)
			switch {
			case st.count(doctor.Fail) > 0:
				icon, fg, bg = iconBan, p.errorC, p.errorSurface
			case st.count(doctor.Warn) > 0:
				icon, fg, bg = iconWarning, p.degraded, p.degradedSurface
			case st.count(doctor.OK) == 0:
				icon, fg, bg = iconMinus, p.muted, p.neutralSurface
			}
		} else {
			bg = p.neutralSurface
		}
		ui.Box().Style(style.Width(tw(9)), style.Height(tw(9)), style.Radius(tw(4.5)), style.Background(bg), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			if running {
				ui.Spinner().Style(style.Width(14), style.Height(14))
				return
			}
			ui.Icon(icon).Style(style.FontSize(15), style.TextColor(fg))
		})
		ui.Column().Style(style.Gap(1), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			label(title, sizeTitle, 18, 600, p.text)
			if running {
				ui.Text(func() string {
					a.uiChecks.Get()
					return fmt.Sprintf("%d of %d done", st.done, len(st.checks))
				}).Style(style.FontSize(sizeCaption), style.FixedLineHeight(15), style.TextColor(p.muted), style.FontFeatures("tnum"))
				return
			}
			label(hint, sizeCaption, 15, 400, p.muted)
		})
	})
}

// checkSettings are the checks whose advice names something in Settings.
var checkSettings = map[string]bool{"daemon": true, "versions": true, "proxy-port": true, "dns": true}

// checkProblem is one thing that is wrong: what, and what to do about it.
func (a *app) checkProblem(p palette, check doctor.Check, r *doctor.Result) {
	icon, fg, bg := iconWarning, p.degraded, p.degradedSurface
	if r.State == doctor.Fail {
		icon, fg, bg = iconBan, p.errorC, p.errorSurface
	}
	ui.Column().Key("problem-"+check.ID).Label(check.Title+" problem").Style(style.Gap(tw(1.5)), style.Padding(tw(2.5), tw(3)), style.Radius(cardRadius), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center)).Children(func() {
			ui.Icon(icon).Style(style.FontSize(12), style.TextColor(fg), style.NoShrink(true))
			label(check.Title, sizeSubhead, 16, 600, fg)
		})
		label(r.Detail, sizeCaption, 15, 500, p.text).Selectable()
		if r.Fix != "" {
			label(strings.ReplaceAll(r.Fix, "`", ""), sizeCaption, 15, 400, p.text).Selectable()
		}
		commands := doctor.Commands(r.Fix)
		for i, command := range commands {
			commandRow(p, fmt.Sprintf("%s-command-%d", check.ID, i), command, "Copy "+command)
		}
		if len(commands) > 0 {
			ui.DynamicOn(binding(a, func() bool { return a.cliState().installed }), func(installed bool) {
				if !installed {
					label("Install the command line tool in Settings to run it.", sizeCaption, 14, 400, p.degraded)
				}
			})
		}
		if checkSettings[check.ID] {
			thinButton(check.ID+"-settings", "Open Settings", false, false, false, p).OnClick(func() {
				defer a.refreshUI()
				a.openCheckSettings()
			})
		}
	})
}

// commandRow is a terminal command in a box of its own, with a button that copies it
// and any more the caller adds.
func commandRow(p palette, key, command, title string, more ...func()) {
	ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
		ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(tw(1.5), tw(2)), style.Radius(tw(1.5)), style.Background(p.subdued), style.BorderWidth(1), style.BorderColor(p.borderDefault)).Children(func() {
			mono(command, sizeCaption, 16, 400, p.text).Style(style.SingleLine(true)).Selectable()
		})
		copyButton(title, command, func(icon *ui.SVG, title string) ui.Element {
			return iconButton(key+"-copy", icon, title, p, iconSM, variantSubtle, 13)
		})
		for _, fn := range more {
			fn()
		}
	})
}

// checkRow is one check: its name, and how it came out.
func (a *app) checkRow(p palette, i int) {
	ui.DynamicOn(func() *doctor.Result {
		a.uiChecks.Get()
		if i >= len(a.checks.results) {
			return nil
		}
		return a.checks.results[i]
	}, func(r *doctor.Result) {
		if i >= len(a.checks.checks) {
			return
		}
		icon, fg, value, valueColor := iconMinus, p.tertiary, "Checking…", p.tertiary
		if r != nil {
			switch r.State {
			case doctor.OK:
				icon, fg, value, valueColor = iconCheck, p.healthy, r.Summary, p.muted
			case doctor.Warn:
				icon, fg, value, valueColor = iconWarning, p.degraded, "Look at this", p.degraded
			case doctor.Fail:
				icon, fg, value, valueColor = iconBan, p.errorC, "Problem", p.errorC
			default:
				value = "Skipped"
			}
		}
		check := a.checks.checks[i]
		ui.Column().Key("check-"+check.ID).Label(check.Title+" check").Style(style.Padding(tw(1.75), tw(3)), style.Gap(1), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Gap(tw(2)), style.Align(style.Center)).Children(func() {
				ui.Icon(icon).Style(style.FontSize(12), style.TextColor(fg), style.NoShrink(true))
				label(check.Title, sizeSubhead, 16, 500, p.text).Style(style.SingleLine(true), style.NoShrink(true))
				label(value, sizeCaption, 15, 400, valueColor).Style(style.SingleLine(true), style.TextAlign(style.End), style.Grow(1), style.Basis(0), style.MinWidth(0))
			})
			if r != nil && r.State == doctor.Skip {
				label(r.Detail, sizeMicro, 13, 400, p.muted).Style(style.Padding(0, 0, 0, 12+tw(2)))
			}
		})
	})
}

func (a *app) checkFooter(p palette) {
	ui.DynamicOn(a.checkKey, func(k checkKey) {
		ui.Row().Style(style.Padding(tw(2.5), pageInset, pageInset), style.Gap(tw(2)), style.NoShrink(true)).Children(func() {
			grow := func(b ui.Element) ui.Element { return b.Style(style.Grow(1), style.Basis(0)) }
			report := ""
			if !k.running {
				report = a.checks.report(a.version)
			}
			copyButton("Copy Report", report, func(_ *ui.SVG, title string) ui.Element {
				return grow(designButton("copy-report", title, false, k.running, false, p, inputHeight, sizeSubhead, 12, inputRadius))
			})
			grow(designButton("check-again", "Check Again", true, k.running, false, p, inputHeight, sizeSubhead, 12, inputRadius)).OnClick(func() {
				defer a.refreshUI()
				a.runChecks()
			})
		})
	})
}

// troubleshootingSection is the way in from Settings.
func (a *app) troubleshootingSection(p palette) {
	titled(p, "TROUBLESHOOTING", nil, func() {
		cardBox(p, func() {
			ui.Column().Key("troubleshoot").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(tw(2))).Children(func() {
					label("Check for Problems", sizeSubhead, 18, 500, p.text)
					thinButton("open-troubleshooting", "Check Now", false, false, false, p).OnClick(func() {
						defer a.refreshUI()
						a.openTroubleshooting()
					})
				})
				label("Finds out why traffic isn't flowing, and says what to do about it.", sizeCaption, 14.85, 400, p.muted)
			})
		})
	})
}
