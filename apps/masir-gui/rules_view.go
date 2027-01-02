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
	// status updates. What it shows follows signals instead.
	row := ui.ButtonBase().Key("rules-row").Style(style.Padding(0, tw(3)), style.MinHeight(32), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
	a.rowSurface(row, "rules-header", style.Color{}, p)
	row.Children(func() {
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(tw(4)), style.Height(tw(4))).Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(iconChevronRight).Style(style.FontSize(13), style.TextColor(p.muted)).Style(style.Rotate(func() float64 {
					a.uiFrame.Get()
					a.uiRevision.Get()
					return 90 * float64(a.motion.rules.x)
				}))
			})
			ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
				count := func() int { a.uiRules.Get(); return len(a.ruleList()) }
				ui.Show(binding(a, func() bool { return count() > 0 }), func() {
					rollingNumber("rules-count", "", sizeMicro, 14, 600, p.muted, false, binding(a, func() string { return fmt.Sprint(count()) })).Style(style.LetterSpacing(0.5))
				})
				ui.DynamicOn(binding(a, func() string { return rulesHeading(count(), a.rulesOn()) }), func(text string) {
					label(text, sizeMicro, 14, 600, p.muted).Style(style.LetterSpacing(0.5), style.SingleLine(true))
				})
			})
		})
		a.rulesHeaderEnd(p)
	})
	row.OnClick(func() {
		defer a.refreshUI()
		a.toggle(sectionRules)
	})
}

// rulesHeading follows the number of rules in the header. Without any, it stands alone.
func rulesHeading(count int, on bool) string {
	text := "RULES"
	switch count {
	case 0:
		text = "NO RULES"
	case 1:
		text = "RULE"
	}
	if !on {
		text += ", PAUSED"
	}
	return text
}

// rulesHeaderEnd is the right side of the header, the same with the rules open and closed. It
// says when what no rule matches goes around the proxy. The proxy is what people expect, so then
// there are pictures of what the rules are about instead. Rules can be paused only from the
// command line, or by an earlier version's switch, so paused ones offer to resume. Closed and
// with Direct too, that nothing uses the proxy is the thing to say.
func (a *app) rulesHeaderEnd(p palette) {
	type end struct {
		direct, resume, icons bool
		name                  string
	}
	ui.DynamicOn(binding(a, func() end {
		a.uiRules.Get()
		direct := a.elseDirect()
		resume := !a.rulesOn() && (!direct || a.open == sectionRules)
		return end{direct: direct && !resume, resume: resume, icons: !direct && a.rulesApply(), name: a.elseName()}
	}), func(e end) {
		switch {
		case e.direct:
			ui.Row().Key("rules-else").Style(style.Gap(tw(1.5)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				label(e.name, sizeCaption, 15, 400, p.muted).Style(style.SingleLine(true))
				badge("Direct", nil, p.direct, p.directSurface, tw(6), 0)
			})
		case e.resume:
			b := ui.ButtonBase().Key("rules-resume").Label("Resume rules").Style(style.Padding(tw(1), tw(1.5)), style.Radius(6), style.Cursor(style.CursorPointer), style.TextColor(p.healthy), style.Hover(style.Background(p.healthySurface)))
			b.Children(func() {
				ui.Text("Resume").Style(style.FontSize(sizeCaption), style.FixedLineHeight(14), style.FontWeight(600))
			})
			b.OnClick(func() {
				defer a.refreshUI()
				a.setRulesEnabled(true)
			})
		case e.icons:
			// The list says it all to a screen reader; here it would be letters without a word.
			ui.Row().Key("rules-icons").AccessHidden(true).Style(style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() { a.ruleIcons(p) })
		}
	})
}

func (a *app) rulesPanel(p palette) {
	panelBar(p, func() { searchInput("rule-search", &a.ruleQuery, "Search or add a rule…", p, a, a.ruleSearchKey) }, func() {
		iconButton("rule-add", iconPlus, "Add rule", p, iconMD, variantSubtle, 12).OnClick(func() {
			defer a.refreshUI()
			a.newRule()
		})
	})
	ui.DynamicOn(a.ruleListKey, func(ruleListKey) { a.rulesPanelRows(p) })
	a.everythingElse(p)
}

// ruleListKey is everything that decides which rows the rules list makes and
// what they show. A local action that changes none of it (a context menu, a
// pause of the rules, a text keystroke, a traffic or status sample) wakes the key
// function, compares equal, and leaves the rows made.
type ruleListKey struct {
	rules   uint64
	pending uint64
	subs    uint64
	query   string
	finds   uint64
	movable bool
}

func (a *app) ruleListKey() ruleListKey {
	a.uiRevision.Get()
	a.uiRules.Get()
	a.uiSubs.Get()
	a.uiIcons.Get() // and the names of apps
	return ruleListKey{
		rules:   a.rulesRev,
		pending: a.rulePendingRev,
		subs:    a.subsRev,
		query:   a.ruleQuery,
		finds:   a.ruleFinds().rev,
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
	}
	ruleQueryCleared := a.ruleQuery == "" && a.lastRuleQuery != ""
	if a.ruleQuery != "" && a.ruleQuery != a.lastRuleQuery {
		// The likeliest are at the top. This leaves the scroll state of the whole list alone.
		a.rulesList.ScrollTo(0, style.Start)
	}
	a.lastRuleQuery = a.ruleQuery

	// The list builds only the rows it shows. Scrolling it closes an open row and menu.

	items := a.cachedRuleListItems()
	// ruleItems is the rows of the list mounted now; scroll restoration and
	// rememberListScroll read its indices against Visible().
	a.ruleItems = items
	a.rulesList.Key = func(i int) any {
		if i < 0 || i >= len(items) {
			return nil
		}
		return ruleItemKey(items[i])
	}
	a.rulesList.Label = func(i int) string {
		if i < 0 || i >= len(items) {
			return ""
		}
		switch it := items[i]; {
		case it.offer != nil:
			return it.offer.title
		case it.rule != nil:
			return a.metaFor(it.rule).info.title
		default:
			return it.heading
		}
	}
	a.rulesList.Header = nil
	if len(items) > 0 && items[0].heading != "" {
		a.rulesList.Header = func(i int) bool { return items[i].heading != "" }
	}
	a.reorderRules(p, items)
	a.rulesList.Menu = func(i int, at ui.Point) {
		if i >= len(items) || items[i].rule == nil {
			return
		}
		tag := items[i].rule.RuleTag
		a.showMenu(ruleMenu{tag: tag, x: at.X, y: at.Y})
		if sw := a.swipes[tag]; sw != nil && sw.open {
			sw.close(c.Now())
			sw.loop.Start()
		}
	}
	searching := strings.TrimSpace(a.ruleQuery) != ""
	if len(items) == 0 && searching {
		a.nothingFoundView(p)
		return
	}
	if len(items) == 0 {
		ui.Column().Key("rule-empty").Style(style.Align(style.Center), style.Justify(style.Center), style.Padding(10, 0)).Children(func() {
			label("No rules configured.", sizeSubhead, 18, 400, p.muted).Style(style.TextAlign(style.Center))
			ui.Show(binding(a, a.elseDirect), func() {
				label("Nothing uses the proxy until you add one.", sizeCaption, 15, 400, p.degraded).Style(style.TextAlign(style.Center))
			})
		})
		return
	}
	if a.open == sectionRules && (!a.ruleScrollRestored || ruleQueryCleared) && len(items) > 0 {
		target := a.findRuleScrollRow(items, a.ruleScrollKey, a.ruleScrollRow)
		a.rulesList.restorePosition(target)
		a.ruleScrollRestored = true
		a.lastRuleTop = target
		a.lastRuleEnd = target
	}
	list := containListScroll(indexedList(&a.rulesList, len(items), func(i int) {
		switch it := items[i]; {
		case it.offer != nil:
			a.offerRow(p, i, *it.offer)
		case it.rule != nil:
			a.ruleRow(p, it)
		default:
			ruleFindHeading(p, it.heading)
		}
	})).Style(style.Padding(0, tw(1.5), tw(1), tw(1)), style.Gap(tw(1.5)), style.NoShrink(true))
	if !searching {
		list.Style(style.MaxHeight(maxRuleListHeight))
		ui.Watch(list.Size().Get, func(v, _ ui.Size) {
			if v.Height > 0 {
				a.ruleListH = v.Height
			}
		})
	} else {
		// As tall as it gets, whatever is found: the window keeps its size while somebody types,
		// and a short list has room for what it could have.
		list.Style(style.Height(maxRuleListHeight))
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
		a.uiRevision.Get() // a pause shows before the daemon's status
		if a.rulesOn() {
			return 1
		}
		return 0.5
	}))

}

// cachedRuleListItems reuses the built rule list items when neither rules, search
// nor optimistic rule overrides have changed. What a search finds is kept by the search, as
// it also depends on the apps and lists.
func (a *app) cachedRuleListItems() []ruleListItem {
	if strings.TrimSpace(a.ruleQuery) != "" {
		a.cachedRuleQuery = a.ruleQuery
		return a.ruleFinds().items
	}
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
	a.lightAdded(p, box, r.RuleTag)
	box.Children(func() {
		ui.Show(func() bool { tick.Get(); return sw.x != 0 }, func() {
			ui.DynamicOn(binding(a, func() bool { return sw.confirmRemove }), func(bool) { a.swipeButtons(p, r, sw) })
		})
		row := ui.Row().Key("rule-row").Style(style.Padding(tw(1.5), tw(1), tw(1.5), tw(1.5)), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
		row.Style(style.X(func() float64 { tick.Get(); return float64(sw.x) }))
		a.rowSurface(row, "rule:"+r.RuleTag, style.Color{}, p, func() bool {
			return a.menu.open && a.menu.config == nil && a.menu.tag == r.RuleTag || a.ruleFind.at == ruleItemKey(it)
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
				a.editRule(r)
			}
		})
	})
}

// ruleContent is what a rule's row shows: the tile, the title, and where it goes.
func (a *app) ruleContent(p palette, it ruleListItem) {
	r := it.rule
	info := a.metaFor(r).info
	ui.Row().Style(style.Gap(tw(2.5)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0), style.MarginEnd(tw(1.5))).Children(func() {
		iconTile(p, func() { a.rulePicture(p, info, tw(7), 18) })
		title := func() ui.Element {
			return ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center), style.MinWidth(0)).Children(func() {
				ui.DynamicOn(func() string { return a.ruleTitle(info) }, func(title string) { ltrLabel(title, sizeBody, 18, 500, p.text) })
				if info.summary != "" {
					mono("· "+info.summary, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true), style.NoShrink(true))
				}
			})
		}
		if it.note == "" {
			title().Style(style.Grow(1), style.Basis(0))
			return
		}
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			title()
			label(it.note, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true))
		})
	})
	a.ruleDestinationBadge(p, r)
}

// ruleTitle is what a rule is called on screen: what it matches, an application by the
// name it gives itself once that is read.
func (a *app) ruleTitle(info info) string {
	a.uiIcons.Get()
	if info.appPath != "" {
		if name, _ := a.apps.lookupRead(info.appPath, a.async, func() { a.post(func() { bump(a.uiIcons) }) }); name != "" {
			return name
		}
	}
	return info.title
}

// rulePicture is what a rule matches, in a tile of size: an application, a flag, a website, or
// a letter until its icon is here. Flags and websites are as large as pic says.
func (a *app) rulePicture(p palette, info info, size, pic float32) {
	k := size / tw(7)
	// Only the tile follows the icon cache.
	ui.Dynamic(func() {
		a.uiIcons.Get()
		var icon *ui.Bitmap
		if info.appPath != "" {
			_, icon = a.apps.lookupRead(info.appPath, a.async, func() { a.post(func() { bump(a.uiIcons) }) })
		}
		switch {
		case icon != nil && info.appPath != "":
			ui.Image(icon).Style(style.Width(size), style.Height(size)).Style(style.Radius(4*k), style.Margin(-4*k, 0, -4*k, 0)).Label("Rule application icon")
		case info.flag != "":
			flagElement(info.flag, pic)
		case a.siteIcons.known[info.site] != nil:
			ui.Image(a.siteIcons.known[info.site]).Style(style.Width(pic), style.Height(pic)).Style(style.Radius(pic * 4 / 18)).Label("Website icon")
		case info.letter != "":
			label(info.letter, sizeBody*k, 18*k, 600, p.muted)
		default:
			ui.Icon(info.icon).Style(style.FontSize(14*k), style.TextColor(p.muted))
		}
	})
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
		return ltr(name) + " left its subscription, so this traffic is blocked."
	}
	return ltr(name) + " left its subscription, so this traffic uses your active server."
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
	switch {
	case it.offer != nil:
		return offerItemKey(*it.offer)
	case it.rule != nil:
		return "r:" + it.rule.RuleTag
	}
	return "h:" + it.heading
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
