package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ruleMenu holds a rule or config context menu and its position in the window.
type ruleMenu struct {
	open          bool
	confirmRemove bool
	configKey     serverKey
	config        *pb.SubscriptionConfig
	tag           string
	x, y          float32
}

const menuWidth = 124

// menuHeight: three items, the divider, the gaps and the padding.
var menuHeight = 3*(2*tw(1.5)+12) + 0.5 + 2*tw(0.5) + 2*tw(0.5) + 2*tw(1) + 2

// contextMenu draws the menu above everything: a small panel of the design's look, with
// the items of a macOS menu — the accent color under the pointer, red for removing.
func (a *app) contextMenu(p palette) {
	ui.Dynamic(func() {
		a.uiRevision.Get()
		a.uiRules.Get()
		if !a.menu.open {
			return
		}
		var rule = a.ruleByTag(a.menu.tag)
		if rule == nil && a.menu.config == nil {
			a.menu.open = false
			return
		}
		height := menuHeight
		if a.menu.config != nil {
			height = 2*tw(1) + 2*tw(1.5) + 12
		}
		ui.Overlay(func() {
			// Anything pressed outside closes it.
			scrim := ui.Box().Key("menu-scrim").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0))
			scrim.OnPointer(func(ev ui.PointerEvent) {
				if ev.Kind == ui.PointerRelease {
					a.menu.open = false
					a.refreshUI()
				}
			})

			x := clamp32(a.menu.x, 4, panelWidth-menuWidth-4)
			y := clamp32(a.menu.y, 4, a.restHeight()-height-4)
			m := ui.Column().Key("menu").Style(s.Position(s.Absolute), s.Left(x), s.Top(y), s.Width(menuWidth), s.Padding(tw(1)), s.Gap(tw(0.5)), s.Radius(10), s.Background(p.elevated), s.BorderWidth(1), s.BorderColor(p.borderDefault))
			if p.dark {
				m.Style(s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.5)})).Style(s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: 0, Color: s.RGBA(0, 0, 0, 0.3)}))
			} else {
				m.Style(s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.22)})).Style(s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: 0, Color: s.RGBA(0, 0, 0, 0.12)}))
			}
			// It pops in: fades and grows from 95% over 100ms.
			m.Style(s.Enter(s.Opacity(0), s.Scale(0.95)), ui.Animate(&ui.Transition{Animation: appMotion(100 * time.Millisecond), Opacity: true, Pose: true}))
			m.Children(func() {
				if cfg := a.menu.config; cfg != nil {
					a.menuItem(p, "open-json", "Open JSON", iconTerminal, false).OnClick(func() {
						defer a.refreshUI()
						a.menu.open = false
						a.fetchServerConfig(a.menu.configKey)
					})
					return
				}
				toggle := "Disable Rule"
				if rule.Disabled {
					toggle = "Enable Rule"
				}
				a.menuItem(p, "edit", "Edit Rule", iconPencil, false).OnClick(func() {
					defer a.refreshUI()
					a.menu.open = false
					a.editRule(rule)
				})
				a.menuItem(p, "toggle", toggle, iconPower, false).OnClick(func() {
					defer a.refreshUI()
					a.menu.open = false
					a.setRuleEnabled(rule.RuleTag, rule.Disabled)
				})
				ui.Box().Style(s.Height(0.5), s.Background(p.borderSubtle), s.Margin(tw(0.5), tw(1)))
				removeTitle := "Remove Rule"
				if a.menu.confirmRemove {
					removeTitle = "Remove"
				}
				a.menuItem(p, "remove", removeTitle, iconTrash, true).OnClick(func() {
					defer a.refreshUI()
					if a.menu.confirmRemove {
						a.menu.open = false
						a.removeRule(rule.RuleTag)
					} else {
						a.menu.confirmRemove = true
					}
				})
			})
		})
	})
}

// menuItem is one row of the menu; it turns the accent color (or red) under the pointer.
func (a *app) menuItem(p palette, key, text string, icon *ui.SVG, danger bool) ui.Element {
	fg, bg := p.text, p.accent
	if danger {
		fg, bg = p.errorC, p.errorC
	}
	b := ui.ButtonBase().Key(key).Label(text).Style(s.Padding(tw(1.5), tw(2)), s.Radius(6), s.Gap(tw(2)), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer), s.NoShrink(true), s.TextColor(fg), s.Hover(s.Background(bg), s.TextColor(s.Hex("#ffffff"))), ui.Animate(&ui.Transition{Animation: appMotion(75 * time.Millisecond), Colors: true}))
	b.Children(func() {
		ui.Icon(icon).Style(s.FontSize(12), s.NoShrink(true))
		ui.Text(text).Style(s.FontSize(sizeSubhead), s.FixedLineHeight(12), s.SingleLine(true))
	})
	return b
}

func (a *app) ruleByTag(tag string) *pb.RoutingRule {
	for _, r := range a.rules.rules {
		if r.RuleTag == tag {
			return r
		}
	}
	return nil
}
