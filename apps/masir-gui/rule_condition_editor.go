package main

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	networkChoices  = []string{"", "tcp", "udp"}
	protocolChoices = []string{"http", "tls", "quic", "bittorrent"}
)

type conditionStatusKey struct {
	count int
	busy  bool
}

func (a *app) ruleConditionEditor(p palette, d ruleCondition) {
	st := &a.rulePage
	if st.conditionRevs == nil {
		st.conditionRevs = map[string]*ui.Signal[uint64]{}
	}
	rev := st.conditionRevs[d.key]
	if rev == nil {
		rev = ui.NewSignal(uint64(0))
		st.conditionRevs[d.key] = rev
	}
	// Reset to Any clears st.values; rebuilding this body is what clears the
	// editor's own local input, segment and toggle state with it.
	ui.DynamicOn(rev.Get, func(uint64) { a.ruleConditionEditorBody(p, d) })
}

func (a *app) ruleConditionEditorBody(p palette, d ruleCondition) {
	c := ui.Current()
	st := &a.rulePage
	switch d.key {
	case "network":
		index := 0
		switch st.values[d.key] {
		case "tcp":
			index = 1
		case "udp":
			index = 2
		}
		networkSeg := ruleSegments("network", &index, p, "Any", "TCP", "UDP")
		networkSeg.Disabled(binding(a, func() bool { return st.busy }))
		networkSeg.OnChange(func() {
			defer a.refreshUI()
			st.values[d.key] = networkChoices[index]
		})
		label("Any includes both TCP and UDP traffic.", sizeMicro, 15, 400, p.muted)
	case "protocol":
		label("Match one or more detected protocols. Requires protocol sniffing.", sizeMicro, 15, 400, p.muted)
		t := c.Theme()
		entries := st.entriesFor(d.key)
		ui.Row().Label("Application protocols").Style(s.Padding(t.Space(0.5)), s.Gap(t.Space(0.5)), s.Radius(t.Radius), s.Background(ruleFieldColor(p)), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.NoShrink(true)).Children(func() {
			for _, value := range protocolChoices {
				selected := ui.NewSignal(slices.Contains(entries, value))
				ui.Watch(binding(a, func() bool { return slices.Contains(st.entriesFor(d.key), value) }), func(v, _ bool) { selected.Set(v) })
				title := strings.ToUpper(value)
				if value == "bittorrent" {
					title = "BitTorrent"
				}
				button := ui.ToggleBase(selected).Key(value).Label(title).Disabled(binding(a, func() bool { return st.busy }))
				ruleSegmentStyle(button, func() bool { return selected.Get() }, p, t).Children(func() { ui.Text(title).Style(s.SingleLine(true), s.TextAlign(s.Center)) })
				button.OnChange(func() {
					defer a.refreshUI()
					if st.busy {
						selected.Set(slices.Contains(st.entriesFor(d.key), value))
						return
					}
					if !selected.Peek() {
						var next []string
						for _, v := range entries {
							if v != value {
								next = append(next, v)
							}
						}
						entries = next
					} else {
						entries = append(entries, value)
					}
					st.values[d.key] = strings.Join(entries, "\n")
				})
			}
		})
	case "port", "sourcePort":
		value := st.values[d.key]
		portIn := labeledInput(p, "ports", "Ports or ranges", &value, "80, 443, 1000-2000", iconHash, p.muted, inputHeight, nil, a).AutoFocus()
		portIn.Disabled(binding(a, func() bool { return st.busy }))
		portIn.OnChange(func() { st.values[d.key] = value; a.refreshUI() })
		label("Separate ports and ranges with commas.", sizeMicro, 15, 400, p.muted)
	case "process":
		a.ruleAppsEditor(p)
		return
	case "domain":
		ui.Column().Style(s.NoShrink(true)).Children(func() {
			ui.Row().Style(s.Padding(6, 8), s.NoShrink(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
					domainSeg := ruleSegments("domain-mode", &st.domainMode, p, "Category", "Domain")
					domainSeg.Disabled(binding(a, func() bool { return st.busy }))
					domainSeg.OnChange(func() {
						defer a.refreshUI()
						st.triggerReveal()
					})
				})
			})
			ui.Show(binding(a, func() bool { return st.domainMode == 0 }), func() {
				a.ruleGeoEditor(p, d)
			}, func() {
				ui.Column().Style(s.Padding(8, 10, 4)).Style(s.Gap(8)).Children(func() {
					label("Domains include subdomains. Use full:example.com for an exact hostname, or regexp: for a regular expression.", sizeMicro, 15, 400, p.muted)
					a.ruleEntryEditor(p, d, "Domain or pattern", "example.com, full:www.example.org")
				})
			})
			ui.DynamicOn(func() conditionStatusKey {
				a.uiRevision.Get()
				return conditionStatusKey{count: len(st.entriesFor(d.key)), busy: st.busy}
			}, func(k conditionStatusKey) {
				ruleSelectionStatusRow(p, "Website selection status", "any-"+d.key, "Clear website selection", "Any website", k.count, k.busy, true, func() {
					a.resetRuleCondition(d.key)
				})
			})
		})
		return
	case "ip":
		ui.Column().Style(s.NoShrink(true)).Children(func() {
			ui.Row().Style(s.Padding(6, 8), s.NoShrink(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
					ipSeg := ruleSegments("ip-mode", &st.ipMode, p, "GeoIP", "Manual")
					ipSeg.Disabled(binding(a, func() bool { return st.busy }))
					ipSeg.OnChange(func() {
						defer a.refreshUI()
						st.triggerReveal()
					})
				})
			})
			ui.Show(binding(a, func() bool { return st.ipMode == 0 }), func() {
				a.ruleGeoEditor(p, d)
			}, func() {
				ui.Column().Style(s.Padding(8, 10, 4)).Style(s.Gap(8)).Children(func() { a.ruleIPInput(p, d) })
			})
			ui.DynamicOn(func() conditionStatusKey {
				a.uiRevision.Get()
				return conditionStatusKey{count: len(st.entriesFor(d.key)), busy: st.busy}
			}, func(k conditionStatusKey) {
				ruleSelectionStatusRow(p, "IP selection status", "any-"+d.key, "Clear IP selection", "Any IP range", k.count, k.busy, true, func() {
					a.resetRuleCondition(d.key)
				})
			})
		})
		return
	case "source":
		a.ruleIPInput(p, d)
	}

	ui.DynamicOn(func() conditionStatusKey {
		a.uiRevision.Get()
		return conditionStatusKey{count: len(st.entriesFor(d.key)), busy: st.busy}
	}, func(k conditionStatusKey) {
		if k.count > 0 {
			ruleSelectionStatusRow(p, "", "any-"+d.key, "", "", k.count, k.busy, false, func() { a.resetRuleCondition(d.key) })
		}
	})
}

func ruleSelectionStatusRow(p palette, rowLabel, resetKey, resetLabel, emptyText string, count int, busy, inset bool, onReset func()) {
	row := ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6))
	if rowLabel != "" {
		row.Label(rowLabel)
	}
	if inset {
		row.Style(s.Padding(6, 10))
	} else {
		row.Style(s.Padding(2, 0, 0))
	}
	row.Children(func() {
		title := emptyText
		if count > 0 {
			title = fmt.Sprintf("%d selected", count)
		}
		label(title, sizeMicro, 15, 400, p.muted)
		if count > 0 {
			btn := rulePanelButton(ui.Button("Reset to Any").Key(resetKey).Disabled(busy))
			if resetLabel != "" {
				btn.Label(resetLabel)
			}
			btn.OnClick(func() {
				onReset()
			})
		}
	})
}

func (a *app) resetRuleCondition(key string) {
	st := &a.rulePage
	st.values[key] = ""
	st.entry = ""
	st.err = ""
	if rev := st.conditionRevs[key]; rev != nil {
		rev.Update(func(v uint64) uint64 { return v + 1 })
	}
	a.refreshUI()
}

// ruleActionHeight is the height of a labelled action inside a rule accordion.
const ruleActionHeight float32 = 24

// rulePanelButton keeps a labelled action compact: the default button's
// padding is sized for a page footer, not a dense form.
func rulePanelButton(btn ui.Element) ui.Element {
	return btn.Style(s.Height(ruleActionHeight), s.Padding(0, 10), s.FontSize(sizeSubhead))
}

// Editing manual IPs preserves independently selected GeoIP categories.
func (a *app) ruleIPInput(p palette, d ruleCondition) {
	var manual, categories []string
	for _, v := range a.rulePage.entriesFor(d.key) {
		if d.key == "ip" && strings.HasPrefix(v, "geoip:") {
			categories = append(categories, v)
		} else {
			manual = append(manual, v)
		}
	}
	value := strings.Join(manual, ", ")
	ipIn := labeledInput(p, d.key+"-ranges", "IP addresses or ranges", &value, "1.1.1.1, 10.0.0.0/8", d.icon, p.muted, inputHeight, nil, a).AutoFocus()
	ipIn.Disabled(binding(a, func() bool { return a.rulePage.busy }))
	ipIn.OnChange(func() { a.rulePage.values[d.key] = strings.Join(append(categories, value), "\n"); a.refreshUI() })
	label("Separate addresses and CIDR ranges with commas.", sizeMicro, 15, 400, p.muted)
}

func (a *app) ruleEntryEditor(p palette, d ruleCondition, title, placeholder string) {
	st := &a.rulePage
	in := labeledInput(p, "condition-entry", title, &st.entry, placeholder, d.icon, p.muted, inputHeight, nil, a).AutoFocus()
	in.Disabled(binding(a, func() bool { return st.busy }))
	add := func() { a.addRuleConditionEntry(d.key); a.refreshUI() }
	in.OnSubmit(add)
	rulePanelButton(ui.Button("Add").Key("add-entry").Disabled(binding(a, func() bool { return st.busy || strings.TrimSpace(st.entry) == "" })).OnClick(add))

	ui.DynamicOn(func() string {
		a.uiRevision.Get()
		return st.values[d.key]
	}, func(string) {
		a.ruleConditionEntries(p, d)
	})
}

func (a *app) addRuleConditionEntry(key string) {
	st := &a.rulePage
	value := strings.TrimSpace(st.entry)
	if value == "" {
		return
	}
	if key == "domain" {
		entries := ruleEntries(key, value)
		for i, entry := range entries {
			if !strings.HasPrefix(entry, "domain:") && !strings.HasPrefix(entry, "full:") && !strings.HasPrefix(entry, "geosite:") && !strings.HasPrefix(entry, "regexp:") && !strings.HasPrefix(entry, "keyword:") && !strings.HasPrefix(entry, "dotless:") && !strings.HasPrefix(entry, "ext:") {
				entries[i] = "domain:" + entry
			}
		}
		value = strings.Join(entries, "\n")
	}
	if err := validateRuleCondition(key, value); err != nil {
		st.err = err.Error()
		return
	}
	entries := ruleEntries(key, st.values[key]+"\n"+value)
	st.values[key] = strings.Join(entries, "\n")
	st.entry, st.err = "", ""
}

func (a *app) ruleConditionEntries(p palette, d ruleCondition) {
	st := &a.rulePage
	entries := st.entriesFor(d.key)
	if d.key == "domain" {
		entries = slices.DeleteFunc(slices.Clone(entries), func(v string) bool { return strings.HasPrefix(v, "geosite:") })
	}
	if len(entries) == 0 {
		return
	}
	if st.entryList == nil {
		st.entryList = new(listState)
	}
	st.entryList.Key = func(i int) any { return entries[i] }
	containListScroll(indexedList(st.entryList, len(entries), func(i int) {
		value := entries[i]
		ui.Row().Key(value).Style(s.Padding(5, 6), s.Gap(5), s.Align(s.Center)).Children(func() {
			label(value, sizeCaption, 16, 400, p.text).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true))
			remove := ui.Button("Remove").Key("remove-entry").Label("Remove " + value)
			remove.Disabled(binding(a, func() bool { return st.busy }))
			rulePanelButton(remove).OnClick(func() {
				defer a.refreshUI()
				var next []string
				for _, v := range st.entriesFor(d.key) {
					if v != value {
						next = append(next, v)
					}
				}
				st.values[d.key] = strings.Join(next, "\n")
			})
		})
	})).Label(d.title+" entries").Style(s.Height(min(200, float32(len(entries))*(ruleActionHeight+10))), s.NoShrink(true), s.Radius(6), s.Background(p.subdued))
}

// Use the same translucent card, recessed content and control surfaces as
// the main panel and subscription details, including over native material.
func ruleFormTheme(p palette, panel bool) ui.Theme {
	c := ui.Current()
	t := *c.Theme()
	t.Inverse = c.Theme().Resolve(s.Palette.Inverse)
	t.InverseText = c.Theme().Resolve(s.Palette.InverseText)
	t.FontSize = sizeSubhead
	t.Spacing = 3
	t.Radius = 6
	t.Text, t.TextMuted = p.text, p.muted
	t.Border = p.borderDefault
	t.Accent, t.AccentHover, t.AccentText = p.accent, p.accentHover, s.Hex("#ffffff")
	t.InactiveAccent = p.accent
	t.Focus = p.borderFocus
	t.Background = s.Transparent
	if panel {
		t.Background = p.subdued
	}
	t.Surface = p.cardHover
	t.SurfaceHover = p.cardActive
	t.SurfacePressed = p.cardActive

	return t
}

func ruleFieldColor(p palette) s.Color { return p.subdued }

// Use MyGo's radio-group behavior, with equal-width segment triggers.
func ruleSegments(key string, selected *int, p palette, options ...string) ui.Element {
	return ruleSegmentsWith(key, selected, p, nil, options...)
}

func ruleSegmentsWith(key string, selected *int, p palette, each func(int, ui.Element, *ui.Signal[int]), options ...string) ui.Element {
	c := ui.Current()
	sig := ui.NewSignal(*selected)
	parts := ui.SegmentedBase(sig)
	parts.Group.Key(key)
	t := c.Theme()
	groupName := key
	switch key {
	case "app-scope":
		groupName = "Application source"
	case "ip-mode":
		groupName = "IP address source"
	case "domain-mode":
		groupName = "Domain matching mode"
	case "geo-scope":
		groupName = "Website list source"
	case "network":
		groupName = "Network type"
	case "destination-kind":
		groupName = "Destination"
	}
	parts.Group.Label(groupName).Style(s.Padding(4)).Style(s.Gap(4)).Style(s.Margin(t.Space(1), 0)).Style(s.Radius(t.Radius)).Style(s.Background(ruleFieldColor(p))).Style(s.BorderWidth(1), s.BorderColor(s.Palette.Border)).Style(s.Shrink(0)).Children(func() {
		for i, title := range options {
			segment := ruleSegmentStyle(parts.Segment().Label(title), func() bool { return sig.Get() == i }, p, t)
			segment.Children(func() { ui.Text(title).Style(s.SingleLine(true), s.TextAlign(s.Center)) })
			if each != nil {
				each(i, segment, sig)
			}
		}
	})
	return parts.Group.OnChange(func() { *selected = sig.Peek() })
}

// Both native radio segments and multi-select toggles share the same surfaces.
func ruleSegmentStyle(segment ui.Element, selected func() bool, p palette, t *ui.Theme) ui.Element {
	segment = segment.Style(s.Grow(1)).Style(s.Basis(0)).Style(s.MinWidth(0)).Style(s.Padding(t.Space(1), 0)).Style(s.Radius(max(t.Radius-6, 0))).Style(s.Cursor(s.CursorPointer)).Style(s.Align(s.Center)).Style(s.Justify(s.Center))
	segment.Style(s.Dynamic(func() s.Attr {
		if selected() {
			// The chosen segment is the design's raised pill: a card surface
			// lifted above the field it sits in. The ring is a spread shadow,
			// so choosing a segment does not change the shared widths.
			return s.Of(s.Background(p.card), s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.12)}, s.BoxShadow{Spread: 1, Color: p.borderDefault}))
		}
		return s.Hover(s.Background(p.cardActive))
	}))
	return segment
}
