package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

var (
	networkChoices  = []string{"", "tcp", "udp"}
	protocolChoices = []string{"http", "tls", "quic", "bittorrent"}
)

func (a *app) ruleConditionEditor(c *ui.Context, p palette, d ruleCondition) {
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
		if ruleSegments(c, "network", &index, p, "Any", "TCP", "UDP") {
			st.values[d.key] = networkChoices[index]
		}
		label(c, "Any includes both TCP and UDP traffic.", sizeMicro, 15, 400, p.muted)
	case "protocol":
		label(c, "Match one or more detected protocols. Requires protocol sniffing.", sizeMicro, 15, 400, p.muted)
		t := c.Theme()
		entries := st.entriesFor(d.key)
		ui.Row(c).Label("Application protocols").Padding(t.Space(0.5)).Gap(t.Space(0.5)).Radius(t.Radius).Background(ruleFieldColor(p)).Border(1, t.Border).Shrink(0).Children(func() {
			for _, value := range protocolChoices {
				selected := slices.Contains(entries, value)
				title := strings.ToUpper(value)
				if value == "bittorrent" {
					title = "BitTorrent"
				}
				button := ui.ToggleBase(c.Key(value), &selected).Label(title).Disabled(st.busy)
				ruleSegmentStyle(button, selected, t).Children(func() { ui.Text(c, title).SingleLine().TextAlign(ui.Center) })
				if button.Changed() {
					if !selected {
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
				}
			}
		})
	case "port", "sourcePort":
		value := st.values[d.key]
		labeledInput(c, p, "ports", "Ports or ranges", &value, "80, 443, 1000-2000", iconHash, p.muted, inputHeight, nil).AutoFocus()
		st.values[d.key] = value
		label(c, "Separate ports and ranges with commas.", sizeMicro, 15, 400, p.muted)
	case "process":
		a.ruleAppsEditor(c, p)
		return
	case "domain":
		ui.Column(c).Shrink(0).Children(func() {
			ui.Row(c).Padding(6, 8).Shrink(0).Children(func() {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
					if ruleSegments(c, "domain-mode", &st.domainMode, p, "Category", "Domain") {
						st.triggerReveal()
					}
				})
			})
			if st.domainMode == 0 {
				a.ruleGeoEditor(c, p, d)
			} else {
				ui.Column(c).Padding(8, 10, 4).Gap(8).Children(func() {
					label(c, "Domains include subdomains. Use full:example.com for an exact hostname, or regexp: for a regular expression.", sizeMicro, 15, 400, p.muted)
					a.ruleEntryEditor(c, p, d, "Domain or pattern", "example.com, full:www.example.org")
				})
			}
			count := len(st.entriesFor(d.key))
			ruleSelectionStatusRow(c, p, "Website selection status", "any-"+d.key, "Clear website selection", "Any website", count, st.busy, true, func() {
				st.resetCondition(d.key)
			})
		})
		return
	case "ip":
		ui.Column(c).Shrink(0).Children(func() {
			ui.Row(c).Padding(6, 8).Shrink(0).Children(func() {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
					if ruleSegments(c, "ip-mode", &st.ipMode, p, "GeoIP", "Manual") {
						st.triggerReveal()
					}
				})
			})
			if st.ipMode == 0 {
				a.ruleGeoEditor(c, p, d)
			} else {
				ui.Column(c).Padding(8, 10, 4).Gap(8).Children(func() { a.ruleIPInput(c, p, d) })
			}
			count := len(st.entriesFor(d.key))
			ruleSelectionStatusRow(c, p, "IP selection status", "any-"+d.key, "Clear IP selection", "Any IP range", count, st.busy, true, func() {
				st.resetCondition(d.key)
			})
		})
		return
	case "source":
		a.ruleIPInput(c, p, d)
	}

	if count := len(st.entriesFor(d.key)); count > 0 {
		ruleSelectionStatusRow(c, p, "", "any-"+d.key, "", "", count, st.busy, false, func() {
			st.resetCondition(d.key)
		})
	}
}

func ruleSelectionStatusRow(c *ui.Context, p palette, rowLabel, resetKey, resetLabel, emptyText string, count int, busy, inset bool, onReset func()) {
	row := ui.Row(c).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6)
	if rowLabel != "" {
		row.Label(rowLabel)
	}
	if inset {
		row.Padding(6, 10)
	} else {
		row.Padding(2, 0, 0)
	}
	row.Children(func() {
		title := emptyText
		if count > 0 {
			title = fmt.Sprintf("%d selected", count)
		}
		label(c, title, sizeMicro, 15, 400, p.muted)
		if count > 0 {
			btn := ui.Button(c.Key(resetKey), "Reset to Any").Disabled(busy)
			if resetLabel != "" {
				btn.Label(resetLabel)
			}
			if btn.Clicked() {
				onReset()
			}
		}
	})
}

// Editing manual IPs preserves independently selected GeoIP categories.
func (a *app) ruleIPInput(c *ui.Context, p palette, d ruleCondition) {
	st := &a.rulePage
	if st.addressText == nil {
		st.addressText = map[string]string{}
	}
	entries := st.entriesFor(d.key)
	// Keep the field exactly as it was typed. Rebuilding its text from the parsed
	// entries every frame would drop a comma the moment it is typed, before the
	// next address follows it. Read the entries only when something else changed
	// them, as Reset to Any or the GeoIP picker does.
	text, ok := st.addressText[d.key]
	if !ok || !slices.Equal(ruleManualEntries(d.key, entries), ruleManualEntries(d.key, ruleEntries(d.key, text))) {
		text = strings.Join(ruleManualEntries(d.key, entries), ", ")
		st.addressText[d.key] = text
	}
	before := text
	categories := ruleOtherEntries(d.key, entries, ruleEntries(d.key, before))
	labeledInput(c, p, d.key+"-ranges", "IP addresses or ranges", &text, "1.1.1.1, 10.0.0.0/8", d.icon, p.muted, inputHeight, nil).AutoFocus()
	if text != before {
		st.addressText[d.key] = text
		st.values[d.key] = strings.Join(append(categories, text), "\n")
	}
	label(c, "Separate addresses and CIDR ranges with commas.", sizeMicro, 15, 400, p.muted)
}

// ruleManualEntries is a condition's entries without the GeoIP categories selected
// beside the manual field.
func ruleManualEntries(key string, entries []string) []string {
	if key != "ip" {
		return entries
	}
	manual := make([]string, 0, len(entries))
	for _, v := range entries {
		if !strings.HasPrefix(v, "geoip:") {
			manual = append(manual, v)
		}
	}
	return manual
}

// ruleOtherEntries is what a condition holds besides the text in the address
// field, so a half-typed category is not kept as a selection of its own.
func ruleOtherEntries(key string, entries, typed []string) []string {
	if key != "ip" {
		return nil
	}
	in := make(map[string]bool, len(typed))
	for _, v := range typed {
		in[v] = true
	}
	other := make([]string, 0, len(entries))
	for _, v := range entries {
		if !in[v] {
			other = append(other, v)
		}
	}
	return other
}

func (a *app) ruleEntryEditor(c *ui.Context, p palette, d ruleCondition, title, placeholder string) {
	st := &a.rulePage
	submitted := labeledInput(c, p, "condition-entry", title, &st.entry, placeholder, d.icon, p.muted, inputHeight, nil).AutoFocus().Submitted()
	if ui.Button(c.Key("add-entry"), "Add").Disabled(st.busy || strings.TrimSpace(st.entry) == "").Clicked() || submitted {
		a.addRuleConditionEntry(d.key)
	}
	a.ruleConditionEntries(c, p, d)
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

func (a *app) ruleConditionEntries(c *ui.Context, p palette, d ruleCondition) {
	st := &a.rulePage
	entries := st.entriesFor(d.key)
	if d.key == "domain" {
		entries = slices.DeleteFunc(slices.Clone(entries), func(v string) bool { return strings.HasPrefix(v, "geosite:") })
	}
	if len(entries) == 0 {
		return
	}
	if st.entryList == nil {
		st.entryList = new(ui.ListState)
	}
	st.entryList.Key = func(i int) any { return entries[i] }
	containListScroll(ui.List(c, st.entryList, len(entries), func(i int) {
		value := entries[i]
		ui.Row(c.Key(value)).Padding(5, 6).Gap(5).AlignItems(ui.Center).Children(func() {
			label(c, value, sizeCaption, 16, 400, p.text).Grow(1).Basis(0).MinWidth(0).SingleLine()
			if ui.Button(c.Key("remove-entry"), "Remove").Label("Remove " + value).Clicked() {
				var next []string
				for _, v := range st.entriesFor(d.key) {
					if v != value {
						next = append(next, v)
					}
				}
				st.values[d.key] = strings.Join(next, "\n")
			}
		})
	})).Label(d.title + " entries").Height(min(200, float32(len(entries))*40)).Shrink(0).Radius(6).Background(p.subdued)
}

// Use the same translucent card, recessed content and control surfaces as
// the main panel and subscription details, including over native material.
func ruleFormTheme(c *ui.Context, p palette, panel bool) ui.Theme {
	t := *c.Theme()
	// Tooltips fall back to Text/Background. Resolve those colors before
	// making the form background transparent, or their text disappears.
	if t.Inverse == ui.Transparent {
		t.Inverse = t.Text
	}
	if t.InverseText == ui.Transparent {
		t.InverseText = t.Background
	}
	t.FontSize = sizeSubhead
	t.Spacing = 3
	t.Radius = 6
	t.Text, t.TextMuted = p.text, p.muted
	t.Border = p.borderDefault
	t.Accent, t.AccentHover, t.AccentText = p.accent, p.accentHover, ui.Hex("#ffffff")
	t.InactiveAccent = p.accent
	t.Focus = p.borderFocus
	t.Background = ui.Transparent
	if panel {
		t.Background = p.subdued
	}
	t.Surface = p.cardHover
	t.SurfaceHover = p.cardActive
	t.SurfacePressed = p.cardActive

	return t
}

func ruleFieldColor(p palette) ui.Color { return p.subdued }

// Use MyGo's radio-group behavior, with equal-width segment triggers.
func ruleSegments(c *ui.Context, key string, selected *int, p palette, options ...string) bool {
	return ruleSegmentsWith(c, key, selected, p, nil, options...)
}

func ruleSegmentsWith(c *ui.Context, key string, selected *int, p palette, each func(int, ui.Element), options ...string) bool {
	empty := *selected < 0
	parts := ui.SegmentedBase(c.Key(key), selected, len(options))
	if empty {
		*selected = -1
	}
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
	parts.Track.Label(groupName).Padding(t.Space(0.5)).Gap(t.Space(0.5)).Radius(t.Radius).Background(ruleFieldColor(p)).Border(1, t.Border).Shrink(0).Children(func() {
		for i, title := range options {
			segment := ruleSegmentStyle(parts.Segment(i).Label(title), i == *selected, t)
			segment.Children(func() { ui.Text(c, title).SingleLine().TextAlign(ui.Center) })
			if each != nil {
				each(i, segment)
			}
		}
	})
	return parts.Track.Changed()
}

// Both native radio segments and multi-select toggles share the same surfaces.
func ruleSegmentStyle(segment ui.Element, selected bool, t *ui.Theme) ui.Element {
	segment = segment.Grow(1).Basis(0).MinWidth(0).Padding(t.Space(1), 0).Radius(max(t.Radius-t.Space(0.5), 0)).Cursor(ui.CursorPointer)
	if selected {
		segment.Background(t.SurfacePressed).Shadow(0, 1, 2, 0, ui.RGBA(0, 0, 0, 0.12))
	} else if segment.Hovered() {
		segment.Background(t.SurfaceHover)
	}
	return segment
}
