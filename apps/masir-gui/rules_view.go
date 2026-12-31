package main

import (
	"fmt"
	"slices"
	"strings"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---- rules ----
func (a *app) rulesHeader(p palette) {
	// The row is built once: rebuilding it on every revision restarted its
	// hover colour animation, so hovering the trigger pulsed with the daemon's
	// status updates. Its count and switch follow signals instead.
	row := ui.ButtonBase().Key("rules-row").Style(style.Padding(0, tw(3)), style.MinHeight(32), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
	a.rowSurface(row, "rules-header", style.Color{}, p)
	count := len(a.ruleList())
	row.Children(func() {
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(tw(4)), style.Height(tw(4))).Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(iconChevronRight).Style(style.FontSize(13), style.TextColor(p.muted)).Style(style.Rotate(func() float64 {
					a.uiFrame.Get()
					a.uiRevision.Get()
					return 90 * float64(a.motion.rules.x)
				}))
			})
			label("RULES", sizeMicro, 14, 500, p.muted).Style(style.LetterSpacing(0.5))
		})
		ui.Row().Style(style.Gap(tw(2)), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
				rollingNumber("rules-count", fmt.Sprint(count), sizeCaption, 15, 400, p.muted, false, func() string {
					a.uiRules.Get()
					a.uiRevision.Get()
					return fmt.Sprint(len(a.ruleList()))
				})
				ui.DynamicOn(func() string {
					a.uiRevision.Get()
					a.uiRules.Get()
					if len(a.ruleList()) == 1 {
						return "rule"
					}
					return "rules"
				}, func(noun string) { label(noun, sizeCaption, 15, 400, p.muted) })
			})
			ui.Row().Style(style.Margin(0, 0, 0, tw(1.5))).Children(func() {
				nativeSwitch("rules-switch", "Use rules", a.rulesOn(), switchSubdued, false, false, p, func(next bool) {
					defer a.refreshUI()
					a.setRulesEnabled(next)
				}, func() bool { a.uiStatus.Get(); a.uiRevision.Get(); return a.rulesOn() })
			})
		})
	})
	row.OnClick(func() {
		defer a.refreshUI()
		a.toggle(sectionRules)
	})
}

func (a *app) rulesPanel(p palette) {
	panelBar(p, func() { searchInput("rule-search", &a.ruleQuery, "Search rules...", p, a) }, func() {
		ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
			iconButton("rule-add", iconPlus, "Add rule", p, iconMD, variantSubtle, 12).OnClick(func() {
				defer a.refreshUI()
				a.newRule()
			})
		})
	})
	ui.DynamicOn(a.ruleListKey, func(ruleListKey) { a.rulesPanelRows(p) })
}

// ruleListKey is everything that decides which rows the rules list makes and
// what they show. A local action that changes none of it (a context menu, the
// rules switch, a text keystroke, a traffic or status sample) wakes the key
// function, compares equal, and leaves the rows made.
type ruleListKey struct {
	rules   uint64
	pending uint64
	subs    uint64
	query   string
	movable bool
}

func (a *app) ruleListKey() ruleListKey {
	a.uiRevision.Get()
	a.uiRules.Get()
	a.uiSubs.Get()
	return ruleListKey{
		rules:   a.rulesRev,
		pending: a.rulePendingRev,
		subs:    a.subsRev,
		query:   a.ruleQuery,
		movable: a.movableRules,
	}
}

func (a *app) rulesPanelRows(p palette) {

	c := ui.Current()
	if a.lastRuleQuery == "" && a.ruleQuery != "" {
		saved := a.ruleQuery
		a.ruleQuery = ""
		a.rememberListScroll(sectionRules)
		a.ruleQuery = saved
		// Filtered rows must not move the saved unfiltered scroll state.
		a.rulesList.ScrollTo(0, style.Start)
	}
	count := len(a.ruleList())

	// The list builds only the rows it shows. Scrolling it closes an open row and menu.

	items := a.cachedRuleListItems()
	// ruleItems is the rows of the list mounted now; scroll restoration and
	// rememberListScroll read its indices against Visible().
	a.ruleItems = items
	a.rulesList.Key = func(i int) any {
		if i == len(items) {
			return rulesHintKey
		}
		if i < 0 || i > len(items) {
			return nil
		}
		return ruleItemKey(items[i])
	}
	// The hint after the last rule is a row of the list, and no rule: it stays where it is.
	a.rulesList.Group = func(i int) (first, end int) {
		if i >= len(items) {
			return 0, 0
		}
		return 0, len(items)
	}
	a.rulesList.Label = func(i int) string {
		if i < 0 || i >= len(items) {
			return ""
		}
		if m := a.metaFor(items[i].rule); m.generated {
			return m.info.title
		}
		return items[i].rule.RuleTag
	}
	a.reorderRules(p, items)
	a.rulesList.Menu = func(i int, at ui.Point) {
		if i >= len(items) {
			return
		}
		tag := items[i].rule.RuleTag
		a.showMenu(ruleMenu{tag: tag, x: at.X, y: at.Y})
		if sw := a.swipes[tag]; sw != nil && sw.open {
			sw.close(c.Now())
			sw.loop.Start()
		}
	}
	height := a.ruleListH
	if height <= 0 {
		height = maxMainListHeight
	}
	if len(items) == 0 {
		msg := "No rules configured."
		if count > 0 {
			msg = "No matching rules found."
		}
		empty := ui.Column().Key("rule-empty").Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			label(msg, sizeSubhead, 18, 400, p.muted).Style(style.TextAlign(style.Center))
		})
		if count > 0 {
			empty.Style(style.Height(height)) // keep the open list's height while a search narrows it
		} else {
			empty.Style(style.Padding(10, 0))
		}
		return
	}
	ruleQueryCleared := a.ruleQuery == "" && a.lastRuleQuery != ""
	a.lastRuleQuery = a.ruleQuery
	if a.open == sectionRules && (!a.ruleScrollRestored || ruleQueryCleared) && len(items) > 0 {
		target := a.findRuleScrollRow(items, a.ruleScrollKey, a.ruleScrollRow)
		a.rulesList.restorePosition(target)
		a.ruleScrollRestored = true
		a.lastRuleTop = target
		a.lastRuleEnd = target
	}
	list := containListScroll(indexedList(&a.rulesList, len(items)+1, func(i int) {
		if i == len(items) {
			a.rulesHintRow(p)
			return
		}
		a.ruleRow(p, items[i])
	})).Style(style.Padding(0, tw(1.5), tw(1), tw(1)), style.Gap(tw(1.5)), style.NoShrink(true))
	if a.ruleQuery == "" {
		list.Style(style.MaxHeight(maxMainListHeight))
		ui.Watch(list.Size().Get, func(v, _ ui.Size) {
			if v.Height > 0 {
				a.ruleListH = v.Height
			}
		})
	} else {
		list.Style(style.Height(height))
	}
	presented := false
	ui.OnFrame(func(ui.Frame) bool { presented = true; return false })
	ui.Watch(func() float32 { return a.rulesList.scroll.Y() }, func(float32, float32) {
		if !presented {
			return
		}
		first, last := a.rulesList.Visible()
		if a.menu.open {
			a.closeMenu()
		}
		if a.lastRuleTop >= 0 && (first != a.lastRuleTop || last != a.lastRuleEnd) {
			if sw := a.swipes[a.openSwipe]; sw != nil {
				sw.close(c.Now())
			}
			if first >= 0 && last >= first && a.ruleScrollRestored && a.ruleQuery == "" {
				a.ruleScrollRow = first
				if first < len(items) {
					a.ruleScrollKey = ruleItemKey(items[first])
				}
				a.saveGUISettingsDebounced()
			}
		}
		a.lastRuleTop, a.lastRuleEnd = first, last

	})

	list.Style(style.Opacity(func() float64 {
		a.uiStatus.Get()
		a.uiRevision.Get() // the switch shows before the daemon's status
		if a.rulesOn() {
			return 1
		}
		return 0.5
	}))

}

// cachedRuleListItems reuses the built rule list items when neither rules, search
// nor optimistic rule overrides have changed.
func (a *app) cachedRuleListItems() []ruleListItem {
	pendingEmpty := len(a.pend.ruleEnabled) == 0 && len(a.pend.ruleRemoved) == 0
	if pendingEmpty && a.ruleItems != nil && a.cachedRuleRev == a.rulesRev &&
		a.cachedRuleQuery == a.ruleQuery &&
		a.cachedRulePend == a.rulePendingRev && slices.Equal(a.cachedRuleSrc, a.rules.rules) {
		return a.ruleItems
	}
	items := a.ruleListItems()
	if pendingEmpty {
		a.cachedRuleRev = a.rulesRev
		a.cachedRuleQuery = a.ruleQuery
		a.cachedRulePend = a.rulePendingRev
		a.cachedRuleSrc = a.rules.rules
	} else {
		a.cachedRuleSrc = nil
	}
	return items
}

const (
	rulesHintHeight float32 = 24
	rulesHintKey            = "rules-hint"
	rulesHint               = "Rules apply top to bottom. The first match wins."
)

// rulesHintRow says what the order means. It is the last row of the list, after the rules, and
// scrolls with them.
func (a *app) rulesHintRow(p palette) {
	ui.Row().Key(rulesHintKey).Style(style.Height(rulesHintHeight), style.Padding(0, tw(1.5)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		label(rulesHint, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true))
	})
}

func (a *app) swipeFor(tag string) *swipe {
	s := a.swipes[tag]
	if s == nil {
		s = &swipe{}
		a.swipes[tag] = s
	}
	return s
}

// ruleRow is a rule of the list: the row itself, which a two-finger swipe left slides over
// the buttons behind it. The list opens its menu.
func (a *app) ruleRow(p palette, it ruleListItem) {
	r := it.rule
	c := ui.Current()
	sw := a.swipeFor(r.RuleTag)
	tick := ui.NewSignal(uint64(0))
	loop := ui.OnFrame(func(ui.Frame) bool {
		now := c.Now()
		if sw.open && a.openSwipe != "" && a.openSwipe != r.RuleTag && sw.mode != swipeTracking {
			sw.close(c.Now())
		}
		if sw.open {
			a.openSwipe = r.RuleTag
		} else if sw.mode == swipeIdle && a.openSwipe == r.RuleTag {
			a.openSwipe = ""
		}
		moving := sw.advance(now)
		tick.Update(func(v uint64) uint64 { return v + 1 })
		a.uiFrame.Notify()
		return moving || sw.mode == swipeTracking
	})
	sw.loop = loop

	box := ui.Box().Key("rule-"+r.RuleTag).Style(style.MinHeight(tw(10)), style.Radius(tw(2)), style.Overflow(style.Clip), style.NoShrink(true))
	box.Children(func() {
		ui.Show(func() bool { tick.Get(); return sw.x != 0 }, func() {
			ui.DynamicOn(binding(a, func() bool { return sw.confirmRemove }), func(bool) { a.swipeButtons(p, r, sw) })
		})
		row := ui.Row().Key("rule-row").Style(style.Padding(tw(1.5), tw(1), tw(1.5), tw(1.5)), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
		row.Style(style.X(func() float64 { tick.Get(); return float64(sw.x) }))
		a.rowSurface(row, "rule:"+r.RuleTag, style.Color{}, p, func() bool {
			return a.menu.open && a.menu.config == nil && a.menu.tag == r.RuleTag
		})
		if r.Disabled {
			row.Style(style.Opacity(0.5))
		}
		// Two fingers on the touchpad swipe the row; a mouse wheel and the vertical scrolling
		// of the list are left alone.
		row.OnScroll(func(ev ui.ScrollEvent) bool {
			if !ev.Precise {
				return false
			}
			cur := a.swipes[r.RuleTag]
			if cur == nil {
				if abs32(ev.DY) > abs32(ev.DX) || ev.DX > -0.3 {
					return false
				}
				cur = a.swipeFor(r.RuleTag)
			}
			took := cur.scroll(ev.DX, ev.DY, c.Now())
			if took {
				loop.Start()
				tick.Notify()
			}
			return took
		})
		row.Children(func() {
			a.ruleContent(p, it)
		})
		row.OnClick(func() {
			defer a.refreshUI()
			if sw.open {
				sw.close(c.Now())
			} else {
				a.openRule(r)
			}
		})
	})
}

// ruleContent is what a rule's row shows: the tile, the title, and where it goes.
func (a *app) ruleContent(p palette, it ruleListItem) {
	r := it.rule
	meta := a.metaFor(r)
	info := meta.info
	ui.Row().Style(style.Gap(tw(2.5)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0), style.MarginEnd(tw(1.5))).Children(func() {
		iconTile(p, func() {
			// Only the tile follows the icon cache.
			ui.Dynamic(func() {
				a.uiIcons.Get()
				var icon *ui.Bitmap
				if info.appPath != "" {
					_, icon = a.apps.lookupRead(info.appPath, a.async, func() { a.post(func() { bump(a.uiIcons) }) })
				}
				switch {
				case icon != nil && info.appPath != "":
					ui.Image(icon).Style(style.Width(tw(7)), style.Height(tw(7))).Style(style.Radius(4), style.Margin(-4, 0, -4, 0)).Label("Rule application icon")
				case info.flag != "":
					flagElement(info.flag, 18)
				case a.siteIcons.known[info.site] != nil:
					ui.Image(a.siteIcons.known[info.site]).Style(style.Width(18), style.Height(18)).Style(style.Radius(4)).Label("Website icon")
				case info.letter != "":
					label(info.letter, sizeBody, 18, 600, p.muted)
				default:
					ui.Icon(info.icon).Style(style.FontSize(14), style.TextColor(p.muted))
				}
			})
		})
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			if !meta.generated {
				// A rule the person named shows that name alone.
				ltrLabel(r.RuleTag, sizeBody, 18, 500, p.text)
				return
			}
			// A rule left with masir's suggested name is shown by what it matches.
			ui.DynamicOn(func() string {
				a.uiIcons.Get()
				if info.appPath != "" {
					if name, _ := a.apps.lookupRead(info.appPath, a.async, func() { a.post(func() { bump(a.uiIcons) }) }); name != "" {
						return name
					}
				}
				return info.title
			}, func(title string) { ltrLabel(title, sizeBody, 18, 500, p.text) })
			if info.summary != "" {
				mono("· "+info.summary, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true), style.NoShrink(true))
			}
		})
	})
	a.ruleDestinationBadge(p, r)
}

// swipeButtons are the buttons behind a row: they slide in from the right as the row slides
// away, fading in over the first few units.
func (a *app) swipeButtons(p palette, r *pb.RoutingRule, sw *swipe) {
	bar := ui.Row().Key("swipe-buttons").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(0), style.Padding(0, tw(1.5), 0, 0), style.Gap(tw(1.5)), style.Align(style.Center), style.Opacity(func() float64 { a.uiFrame.Get(); return float64(sw.buttonsOpacity()) }), style.X(func() float64 { a.uiFrame.Get(); return float64(sw.buttonsX()) }))
	bar.Children(func() {
		if sw.confirmRemove {
			ruleRemoveButton(p, "confirm-swipe-remove", tw(7), false).OnClick(func() {
				if !confirmReady(sw.confirmAt) {
					return
				}
				sw.close(ui.Current().Now())
				a.removeRule(r.RuleTag)
				a.refreshUI()
			})
			return
		}
		title := "Disable Rule"
		if r.Disabled {
			title = "Enable Rule"
		}
		a.swipeButton(p, "power", title, iconPower, false, !r.Disabled).OnClick(func() { sw.close(ui.Current().Now()); a.setRuleEnabled(r.RuleTag, r.Disabled); a.refreshUI() })
		a.swipeButton(p, "edit", "Edit Rule", iconPencil, false, true).OnClick(func() { sw.close(ui.Current().Now()); a.editRule(r); a.refreshUI() })
		a.swipeButton(p, "delete", "Remove Rule", iconTrash, true, true).OnClick(func() { sw.confirmRemove, sw.confirmAt = true, ui.Current().Now(); a.refreshUI() })
	})
}

func (a *app) swipeButton(p palette, key, title string, icon *ui.SVG, danger, active bool) ui.Element {
	bg, border, fg, hoverBG, hoverFG := p.subdued, p.borderDefault, p.muted, p.cardActive, p.text
	if danger {
		bg, border, hoverBG, hoverFG = p.cardHover, p.borderSubtle, p.errorSurface, p.errorC
	} else if !active {
		bg, border, fg = p.card, p.borderSubtle, p.tertiary
	}
	b := ui.ButtonBase().Key(key).Label(title).Tooltip(title).Style(style.Width(tw(7)), style.Height(tw(7)), style.Radius(6), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer), style.Background(bg), style.BorderWidth(1), style.BorderColor(border), style.TextColor(fg), style.Hover(style.Background(hoverBG), style.TextColor(hoverFG)))
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(13)) })
	return b
}

// ruleDestinationBadge is destinationBadge for a saved rule. It warns when the rule's
// pinned server is gone and its traffic goes somewhere else.
func (a *app) ruleDestinationBadge(p palette, r *pb.RoutingRule) {
	switch {
	case missingServerText(r) == "":
		a.destinationBadge(p, r.Target)
	case r.ResolvedOutboundTag == "block":
		badge("Blocked", iconWarning, p.degraded, p.degradedSurface, tw(7), 12)
	default:
		badge("Active server", iconWarning, p.degraded, p.degradedSurface, tw(7), 12)
	}
}

// missingServerText explains a rule whose pinned server is gone, or is empty.
func missingServerText(r *pb.RoutingRule) string {
	if !r.FellBack || r.Disabled || !strings.HasPrefix(r.Target, "config:") {
		return ""
	}
	name := r.TargetName
	if name == "" {
		name = "The pinned server"
	}
	if r.ResolvedOutboundTag == "block" {
		return ltr(name) + " is no longer in its subscription, so this traffic is blocked. Edit the rule to pick another server."
	}
	return ltr(name) + " is no longer in its subscription, so this traffic uses your active server. Edit the rule to pick another server."
}

// destinationBadge says where a rule's traffic goes.
func (a *app) destinationBadge(p palette, target string) {
	switch {
	case target == "block":
		badge("Block", iconBan, p.errorC, p.errorSurface, tw(7), 12)
	case target == "proxy":
		badge("Proxy", iconShuffle, p.healthy, p.healthySurface, tw(7), 12)
	case target == "direct":
		badge("Direct", iconDirect, p.direct, p.directSurface, tw(7), 12)
	default:
		flag, name := "🌐", strings.TrimPrefix(strings.TrimPrefix(target, "outbound:"), "config:")
		if strings.HasPrefix(target, "config:") {
			flag, name = a.pinnedServer(strings.TrimPrefix(target, "config:"))
		}
		ui.Row().Style(style.Gap(tw(1)), style.Padding(tw(0.5), tw(1.5)), style.Radius(6), style.Background(p.pinnedSurface), style.Height(tw(7)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			flagElement(flag, 14)
			label(ltr(name), sizeSubhead, 14, 500, p.pinned).Style(style.SingleLine(true), style.MaxWidth(120))
		})
	}
}

// pinnedServer is the flag and country of the server a "sub/cfg" target points at.
func (a *app) pinnedServer(ref string) (flag, name string) {
	sub, cfg, _ := strings.Cut(ref, "/")
	if s, ok := a.subscriptions.byKey[serverKey{sub, cfg}]; ok {
		f, t, _ := serverDisplay(s)
		return f, t
	}
	for _, s := range a.subscriptions.servers {
		if s.key.sub == sub && s.key.cfg == cfg {
			f, t, _ := serverDisplay(s)
			return f, t
		}
	}
	for _, r := range a.rules.rules { // gone, but the rule kept its name
		if r.TargetName != "" && r.Target == "config:"+ref {
			return "🌐", r.TargetName
		}
	}
	return "🌐", ref
}

func ruleItemKey(it ruleListItem) string {
	return "r:" + it.rule.RuleTag
}

func (a *app) findRuleScrollRow(items []ruleListItem, key string, savedRow int) int {
	if key != "" {
		for i, it := range items {
			if ruleItemKey(it) == key {
				return i
			}
		}
	}
	if savedRow > 0 {
		if savedRow >= len(items) {
			return len(items) - 1
		}
		return savedRow
	}
	return -1
}
