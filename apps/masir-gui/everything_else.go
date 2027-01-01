package main

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The rules end with a row for what none of them matched: the daemon's fallback, shown as
// the rule it is in effect. It can't be moved or removed, so it is no row of the list but
// stands under it, in view wherever the rules are scrolled.

// everythingElseHeight is the row with its choices closed.
const everythingElseHeight float32 = 40

// maxRuleListHeight leaves the row its room, so the panel is as tall with the rules open as
// with the servers, and keeps its size when one opens in place of the other.
const maxRuleListHeight = maxMainListHeight - everythingElseHeight

// The two places it can go, as the panel and the tray menu call them.
const (
	elseProxy      = "Proxy"
	elseGoesDirect = "Direct"
)

// elseDirect reports whether what no rule matches goes around the proxy.
func (a *app) elseDirect() bool { return a.fallback() == pb.Fallback_FALLBACK_DIRECT }

// rulesApply reports whether any rule is there to match: one that is on, while they all
// aren't paused.
func (a *app) rulesApply() bool {
	if !a.rulesOn() {
		return false
	}
	for _, r := range a.ruleList() {
		if !r.Disabled {
			return true
		}
	}
	return false
}

// elseName is what the fallback covers. With no rule to match, that is all there is.
func (a *app) elseName() string {
	if a.rulesApply() {
		return "Everything else"
	}
	return "Everything"
}

func (a *app) elseDestination() string {
	if a.elseDirect() {
		return elseGoesDirect
	}
	return elseProxy
}

func (a *app) everythingElse(p palette) {
	progress := frameBinding(a, func() float32 { return a.motion.elsePicker.x })
	ui.Column().Key("everything-else").Style(style.NoShrink(true), style.Background(p.cardHover)).Children(func() {
		ui.Box().Style(style.Height(1), style.Background(p.borderDefault), style.NoShrink(true))
		ui.Column().Style(style.Padding(tw(1)), style.NoShrink(true)).Children(func() {
			row := ui.ButtonBase().Key("else-row").Label(binding(a, func() string { a.uiRules.Get(); return a.elseName() + ": " + a.elseDestination() })).Expanded(frameBinding(a, func() bool { return a.choosingElse })).Style(style.Height(tw(10)), style.Padding(tw(1.5), tw(1), tw(1.5), tw(1.5)), style.Radius(tw(2)), style.Gap(tw(2.5)), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer), style.NoShrink(true))
			a.rowSurface(row, "else-row", style.Color{}, p)
			row.Children(func() {
				iconTile(p, func() { ui.Icon(iconAsterisk).Style(style.FontSize(15), style.TextColor(p.muted)) })
				ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
					ui.DynamicOn(binding(a, func() string { a.uiRules.Get(); return a.elseName() }), func(name string) {
						label(name, sizeBody, 18, 500, p.text).Style(style.SingleLine(true))
					})
				})
				ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					ui.DynamicOn(binding(a, a.elseDirect), func(direct bool) {
						if direct {
							a.destinationBadge(p, "direct")
						} else {
							a.destinationBadge(p, "proxy")
						}
					})
					// Beside the badge, as on the server's row: it is the row that unfolds.
					ui.Box().Style(style.Width(tw(4)), style.Height(tw(4)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
						ui.Icon(iconChevronDown).Style(style.FontSize(15), style.TextColor(p.tertiary), style.Rotate(func() float64 { return 180 * float64(progress()) }))
					})
				})
			})
			row.OnClick(func() {
				defer a.refreshUI()
				a.choosingElse = !a.choosingElse
				a.requestHeight()
			})
			a.elseChoices(p, progress)
		})
	})
}

// elseChoices unfolds under the row with the two places the rest can go.
func (a *app) elseChoices(p palette, progress func() float32) {
	natural := ui.NewSignal(a.elseHeight)
	host := ui.Column().Key("else-choices").Style(style.NoShrink(true), style.Overflow(style.ClipY),
		style.Height(func() float64 { return float64(natural.Get() * progress()) }),
		style.Opacity(func() float64 { return float64(progress()) }))
	host.Children(func() {
		ui.Show(func() bool { return progress() > 0 || a.choosingElse }, func() {
			inner := ui.Column().Role(ui.RoleRadioGroup).Label("Everything else").Style(style.NoShrink(true), style.Gap(tw(1)), style.Padding(tw(1), tw(1), tw(1)))
			inner.Children(func() {
				ui.DynamicOn(binding(a, func() bool { a.uiRules.Get(); return a.rulesApply() }), func(rules bool) {
					proxy, direct := "Uses the proxy, except for your rules", "Skips the proxy, except for your rules"
					if !rules {
						proxy, direct = "Everything uses the proxy", "Nothing uses the proxy"
					}
					a.elseChoice(p, pb.Fallback_FALLBACK_PROXY, elseProxy, proxy, iconShuffle, p.healthy)
					a.elseChoice(p, pb.Fallback_FALLBACK_DIRECT, elseGoesDirect, direct, iconDirect, p.direct)
				})
			})
			size := inner.Size()
			ui.Watch(size.Get, func(v, _ ui.Size) {
				if v.Height > 0 {
					a.elseHeight = v.Height
					natural.Set(v.Height)
				}
			})
		})
	})
}

// elseChoice is one of them. The picked one has the accent color whichever it is: in the
// grey of Direct it looked switched off, and the other one with it. The circle says that the
// other can be picked.
func (a *app) elseChoice(p palette, f pb.Fallback, name, detail string, icon *ui.SVG, fg style.Color) {
	picked := binding(a, func() bool { return a.elseDirect() == (f == pb.Fallback_FALLBACK_DIRECT) })
	b := ui.ButtonBase().Key("else-"+name).Label(name).Description(detail).Role(ui.RoleRadio).Checked(picked).Style(style.Padding(tw(2), tw(2.5)), style.Gap(tw(2.5)), style.Radius(tw(2)), style.BorderWidth(1), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer), style.NoShrink(true), style.Dynamic(func() style.Attr {
		if picked() {
			return style.Of(style.Background(p.accentSurface), style.BorderColor(p.accent))
		}
		return style.Of(style.Background(p.card), style.BorderColor(p.borderDefault), style.Hover(style.Background(p.cardActive), style.BorderColor(p.tertiary)))
	}), ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true}))
	b.Children(func() {
		ui.Icon(icon).Style(style.FontSize(15), style.NoShrink(true), style.Dynamic(func() style.Attr {
			if picked() {
				return style.TextColor(p.accent)
			}
			return style.TextColor(fg)
		}))
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			label(name, sizeSubhead, 16, 600, p.text)
			label(detail, sizeCaption, 15, 400, p.muted).Style(style.SingleLine(true))
		})
		ui.Box().Style(style.Width(16), style.Height(16), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Dynamic(func() style.Attr {
			if picked() {
				return style.Background(p.accent)
			}
			return style.Of(style.BorderWidth(1.5), style.BorderColor(p.tertiary))
		})).Children(func() {
			ui.Show(picked, func() { ui.Icon(iconCheck).Style(style.FontSize(10), style.TextColor(style.Hex("#ffffff"))) })
		})
	})
	b.OnClick(func() {
		defer a.refreshUI()
		a.choosingElse = false
		a.requestHeight()
		if !picked() {
			a.setFallback(f)
		}
	})
}
