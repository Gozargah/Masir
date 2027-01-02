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
	confirmAt     time.Time // when confirmRemove was asked
	configKey     serverKey
	config        *pb.SubscriptionConfig
	tag           string
	x, y          float32
}

const (
	menuWidth       = 124
	serverMenuWidth = 178 // "Remove from Favourites"
	menuRowHeight   = 24  // fixed, so a menu near the panel's end is placed by its drawn height
)

// menuRows is the height of a menu with n items and, if divided, the line above the last.
func menuRows(n int, divided bool) float32 {
	h := float32(n)*menuRowHeight + float32(n-1)*tw(0.5) + 2*tw(1) + 2
	if divided {
		h += 0.5 + 3*tw(0.5)
	}
	return h
}

// menuHeight is the height of the rule menu.
var menuHeight = menuRows(3, true)

// showMenu opens or moves the context menu. It wakes the menu and the row
// surfaces, not the page: no list is rebuilt to show it.
func (a *app) showMenu(m ruleMenu) {
	m.open = true
	a.menu = m
	bump(a.uiMenu)
}

// closeMenu closes the menu and forgets a pending confirmation.
func (a *app) closeMenu() {
	if !a.menu.open && !a.menu.confirmRemove {
		return
	}
	a.menu.open, a.menu.confirmRemove = false, false
	bump(a.uiMenu)
}

// validateMenu closes a menu whose target the daemon no longer lists.
func (a *app) validateMenu() {
	if !a.menu.open {
		return
	}
	if a.menu.config != nil {
		if _, ok := a.subscriptions.byKey[a.menu.configKey]; !ok {
			a.closeMenu()
		}
		return
	}
	if a.menu.tag != "" && a.ruleByTag(a.menu.tag) == nil {
		a.closeMenu()
	}
}

// menuKey is what the menu is and where it sits. The rule's current disabled
// state and the remove confirmation are bound one level in, so confirming or
// a refetch does not replay the pop-in.
type menuKey struct {
	open   bool
	config bool
	local  bool // one of the person's own servers
	edited bool // the person's version of a provider's
	copies bool // the daemon keeps such servers, and gives share links
	tag    string
	key    serverKey
	x, y   float32
}

func (a *app) menuKeyOf() menuKey {
	a.uiMenu.Get()
	m := &a.menu
	k := menuKey{open: m.open, config: m.config != nil, copies: a.localServers, tag: m.tag, key: m.configKey, x: m.x, y: m.y}
	if k.config {
		k.local, k.edited = a.isLocal(k.key.sub), m.config.GetEditedFrom() != ""
	}
	return k
}

// contextMenu draws the menu above everything: a small panel of the design's look, with
// the items of a macOS menu — the accent color under the pointer, red for removing.
func (a *app) contextMenu(p palette) {
	ui.DynamicOn(a.menuKeyOf, func(k menuKey) {
		if !k.open {
			return
		}
		if !k.config && a.ruleByTag(k.tag) == nil {
			return
		}
		height, width := menuHeight, float32(menuWidth)
		if k.config {
			width = serverMenuWidth
			switch {
			case k.local || k.edited:
				height = menuRows(6, true)
			case k.copies:
				height = menuRows(5, false)
			default:
				height = menuRows(3, false)
			}
		}
		ui.Overlay(func() {
			// Anything pressed outside closes it.
			scrim := ui.Box().Key("menu-scrim").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0))
			scrim.OnPointer(func(ev ui.PointerEvent) {
				if ev.Kind == ui.PointerRelease {
					a.closeMenu()
				}
			})

			x := clamp32(k.x, 4, panelWidth-width-4)
			y := clamp32(k.y, 4, a.restHeight()-height-4)
			m := ui.Column().Key("menu").Style(s.Position(s.Absolute), s.Left(x), s.Top(y), s.Width(width), s.Padding(tw(1)), s.Gap(tw(0.5)), s.Radius(10), s.Background(p.elevated), s.BorderWidth(1), s.BorderColor(p.borderDefault))
			if p.dark {
				m.Style(s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.5)})).Style(s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: 0, Color: s.RGBA(0, 0, 0, 0.3)}))
			} else {
				m.Style(s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.22)})).Style(s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: 0, Color: s.RGBA(0, 0, 0, 0.12)}))
			}
			// It pops in: fades and grows from 95% over 100ms. The key changes
			// only when the menu opens or moves.
			m.Style(s.Enter(s.Opacity(0), s.Scale(0.95)), ui.Animate(&ui.Transition{Animation: appMotion(100 * time.Millisecond), Opacity: true, Pose: true}))
			m.Children(func() {
				if k.config {
					a.serverMenu(p, k)
					return
				}
				ui.DynamicOn(func() bool {
					a.uiMenu.Get()
					a.uiRules.Get()
					r := a.ruleByTag(k.tag)
					return r != nil && r.Disabled
				}, func(disabled bool) {
					toggle := "Disable Rule"
					if disabled {
						toggle = "Enable Rule"
					}
					a.menuItem(p, "toggle", toggle, iconPower, false).OnClick(func() {
						a.closeMenu()
						a.setRuleEnabled(k.tag, disabled)
						a.refreshUI() // the optimistic state shows at once
					})
				})
				a.menuItem(p, "edit", "Edit Rule", iconPencil, false).OnClick(func() {
					a.closeMenu()
					if r := a.ruleByTag(k.tag); r != nil {
						a.editRule(r)
					}
				})
				ui.Box().Style(s.Height(0.5), s.Background(p.borderSubtle), s.Margin(tw(0.5), tw(1)))
				ui.DynamicOn(func() bool {
					a.uiMenu.Get()
					return a.menu.confirmRemove
				}, func(confirm bool) {
					title := "Remove Rule"
					if confirm {
						title = "Remove"
					}
					a.menuItem(p, "remove", title, iconTrash, true).OnClick(func() {
						if a.menu.confirmRemove {
							if !confirmReady(a.menu.confirmAt) {
								return
							}
							a.closeMenu()
							a.removeRule(k.tag)
							a.refreshUI() // the optimistic removal shows at once
							return
						}
						a.menu.confirmRemove, a.menu.confirmAt = true, ui.Current().Now()
						bump(a.uiMenu)
					})
				})
			})
		})
	})
}

// serverMenu is the same for a server of the person's own and one of a provider's, except
// that a provider's can't be deleted: it is listed again. The person's version of one can.
func (a *app) serverMenu(p palette, k menuKey) {
	item := func(key, text string, icon *ui.SVG, do func()) {
		a.menuItem(p, key, text, icon, false).OnClick(func() {
			defer a.refreshUI()
			a.closeMenu()
			do()
		})
	}
	item("test-latency", "Test Latency", iconZap, func() {
		if srv, ok := a.subscriptions.byKey[k.key]; ok {
			a.testServers(srv)
		}
	})
	favourite, star := "Add to Favourites", iconStar
	if a.isFavourite(k.key) {
		favourite, star = "Remove from Favourites", iconStarFilled
	}
	// Like the star on the row, this leaves the list as it is until its next render, so
	// nothing moves under the pointer.
	a.menuItem(p, "favourite", favourite, star, false).OnClick(func() {
		a.closeMenu()
		a.toggleFavourite(k.key)
	})
	// An older service can't change a provider's server. Edit says so then, and what to do.
	item("edit", "Edit", iconPencil, func() { a.editServer(k.key) })
	if k.local || k.copies {
		duplicate := "Copy to My Servers"
		if k.local {
			duplicate = "Duplicate"
		}
		item("duplicate", duplicate, iconCopy, func() { a.duplicateServer(k.key) })
		item("share-link", "Copy Share Link", iconLink, func() { a.copyShareLink(k.key) })
	}
	if !k.local && !k.edited {
		return
	}
	ui.Box().Style(s.Height(0.5), s.Background(p.borderSubtle), s.Margin(tw(0.5), tw(1)))
	ui.DynamicOn(func() bool {
		a.uiMenu.Get()
		return a.menu.confirmRemove
	}, func(confirm bool) {
		title := "Delete"
		if confirm {
			title = "Confirm Delete"
		}
		a.menuItem(p, "delete", title, iconTrash, true).OnClick(func() {
			defer a.refreshUI()
			if a.menu.confirmRemove {
				if !confirmReady(a.menu.confirmAt) {
					return
				}
				a.closeMenu()
				a.deleteServer(k.key)
				return
			}
			a.menu.confirmRemove, a.menu.confirmAt = true, ui.Current().Now()
			bump(a.uiMenu)
		})
	})
}

// menuItem is one row of the menu; it turns the accent color (or red) under the pointer.
func (a *app) menuItem(p palette, key, text string, icon *ui.SVG, danger bool) ui.Element {
	fg, bg := p.text, p.accent
	if danger {
		fg, bg = p.errorC, p.errorC
	}
	b := ui.ButtonBase().Key(key).Label(text).Style(s.Height(menuRowHeight), s.Padding(0, tw(2)), s.Radius(6), s.Gap(tw(2)), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer), s.NoShrink(true), s.TextColor(fg), s.Hover(s.Background(bg), s.TextColor(s.Hex("#ffffff"))), ui.Animate(&ui.Transition{Animation: appMotion(75 * time.Millisecond), Colors: true}))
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
