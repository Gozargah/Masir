package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The editor's page. What the rule matches scrolls; where it goes, the sentence that reads
// it back and the buttons stay in view under it.

// A kind with more entries than ruleEntriesShown shows only the first ruleEntriesFolded.
const (
	ruleEntriesShown  = 8
	ruleEntriesFolded = 5
)

func (a *app) ruleEditView(p palette) {
	st := &a.rulePage
	title := "New Rule"
	var toggle func()
	if st.original != "" {
		title, toggle = "Rule", func() { a.ruleSwitch(p) }
	}
	a.ruleLayout(p, ruleLayout{
		path: ruleEditPath, title: title, action: toggle,
		top:    func() { a.ruleNotes(p) },
		key:    a.ruleEditKey,
		rows:   func() []ruleRow { return a.ruleEditRows(p) },
		footer: func() { a.ruleEditFooter(p) },
	})
}

// liveRule is the rule being edited as the list has it now, or nil: of a new rule, and of
// one that is gone.
func (a *app) liveRule() *pb.RoutingRule {
	if a.rulePage.original == "" {
		return nil
	}
	for _, r := range a.ruleList() {
		if r.RuleTag == a.rulePage.original {
			return r
		}
	}
	return nil
}

// ruleGone reports whether the rule was removed while its page was open, as the command
// line can.
func (a *app) ruleGone() bool {
	return a.rulePage.original != "" && a.listsLoaded && a.ruleByTag(a.rulePage.original) == nil
}

func (a *app) ruleSwitch(p palette) {
	on := binding(a, func() bool {
		a.uiRules.Get()
		r := a.liveRule()
		return r != nil && !r.Disabled
	})
	ui.DynamicOn(binding(a, func() bool { a.uiRules.Get(); return a.liveRule() == nil }), func(gone bool) {
		if gone {
			return
		}
		nativeSwitch("rule-enabled", "Use this rule", on(), switchDefault, false, false, p, func(next bool) {
			defer a.refreshUI()
			if !a.rulePage.busy {
				a.setRuleEnabled(a.rulePage.original, next)
			}
		}, on)
	})
}

// ---- over the rows ----

func (a *app) ruleNotes(p palette) {
	st := &a.rulePage
	note := func(read func() string, draw func(string)) {
		ui.DynamicOn(binding(a, func() string { a.uiRules.Get(); a.uiSubs.Get(); return read() }), func(text string) {
			if text != "" {
				topItem(func() { draw(text) })
			}
		})
	}
	note(func() string {
		if st.restored {
			return "Picked up where you left off"
		}
		return ""
	}, func(text string) {
		ui.Row().Style(s.Padding(0, 2), s.Gap(8), s.Align(s.Center)).Children(func() {
			label(text, sizeCaption, 16, 400, p.muted).Style(s.Grow(1), s.Basis(0), s.MinWidth(0))
			ruleLink("start-over", "Start over", p, func() {
				defer a.refreshUI()
				if !st.busy {
					a.startOver()
				}
			})
		})
	})
	note(func() string {
		switch {
		case a.ruleGone():
			return "This rule is gone. It was removed somewhere else, so there is nothing to save."
		case st.invalid:
			return "Masir can't read what this rule matches, so it can't be changed here. You can still turn it off or remove it."
		}
		return ""
	}, func(text string) { ruleWarning(p, "Rule problem", text, "", nil) })
	note(func() string {
		// A server picked since answers it.
		if r := a.ruleByTag(st.original); r != nil && r.Target == st.target {
			return missingServerText(r)
		}
		return ""
	}, func(text string) {
		ruleWarning(p, "Server is gone", text, "Pick another server", func() {
			defer a.refreshUI()
			a.openRulePage(ruleServerPath)
		})
	})
	note(func() string {
		r := a.liveRule()
		switch {
		case r == nil || !r.Disabled:
			return ""
		case r.DisabledReason != "":
			return r.DisabledReason
		}
		return "This rule is off. While off, later rules decide."
	}, func(text string) { label(text, sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2)) })
	note(func() string {
		if name := countryNameOfHalf(st); name != "" {
			part, other := "websites", "addresses"
			if st.half == "ip" {
				part, other = other, part
			}
			return fmt.Sprintf("The rule for %s's %s is saved. This one adds its %s.", name, part, other)
		}
		return ""
	}, func(text string) { label(text, sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2)) })
}

// countryNameOfHalf is the country of which one rule is saved and the other is on the page.
func countryNameOfHalf(st *rulePageState) string {
	switch st.half {
	case "domain":
		for _, v := range st.entriesFor("ip") {
			if code, ok := strings.CutPrefix(v, "geoip:"); ok {
				return countryName(code)
			}
		}
	case "ip":
		for _, v := range st.entriesFor("domain") {
			if code, ok := strings.CutPrefix(v, "geosite:"); ok {
				return countryName(strings.TrimPrefix(code, "category-"))
			}
		}
	}
	return ""
}

// ---- the rows ----

type ruleEditRowsKey struct {
	values                 [8]string
	lead, country, opened  string
	showExtra, asks, fresh bool
}

func (a *app) ruleEditKey() any {
	st := &a.rulePage
	k := ruleEditRowsKey{lead: st.lead, country: st.country, showExtra: st.showExtra, fresh: st.original == ""}
	for i, kind := range ruleKinds {
		k.values[i] = st.values[kind.key]
	}
	k.opened = strings.Join(slices.Sorted(maps.Keys(st.opened)), " ")
	k.asks = st.asks()
	return k
}

// asks reports whether the page asks what the rule is about.
func (st *rulePageState) asks() bool { return !st.answered() && !st.invalid }

func (a *app) ruleEditRows(p palette) []ruleRow {
	st := &a.rulePage
	if st.asks() {
		return a.ruleQuestionRows(p)
	}
	var rows []ruleRow
	if st.country != "" {
		rows = append(rows, headingRow(p, "country", "THIS COUNTRY", true))
		rows = append(rows, onCard(p, []ruleRow{a.ruleCountryRow(p)})...)
	}
	for _, k := range st.kinds() {
		switch len(rows) {
		case 0:
			title := k.one
			if len(st.entriesFor(k.key)) > 1 {
				title = k.many
			}
			rows = append(rows, headingRow(p, k.key, title, true))
		default:
			and := "AND"
			if !slices.ContainsFunc(rows, func(r ruleRow) bool { return strings.HasPrefix(r.key, "and-") }) {
				and = "AND ONLY WHEN"
			}
			rows = append(rows, ruleAndRow(p, k.key, and))
			if len(st.entriesFor(k.key)) > 1 {
				rows = append(rows, headingRow(p, k.key, k.many, true))
			}
		}
		rows = append(rows, onCard(p, a.ruleEntryRows(p, k))...)
	}
	if len(st.extra) > 0 {
		rows = append(rows, headingRow(p, "extra", "SET IN THE TERMINAL", len(rows) == 0))
		rows = append(rows, onCard(p, a.ruleExtraRows(p))...)
	}
	if len(st.unused()) > 0 && !st.invalid {
		text := "Narrow it down…"
		if len(st.kinds()) > 1 || st.country != "" && len(st.kinds()) > 0 {
			text = "+ Narrow it down more"
		}
		rows = append(rows, linkRow("narrow", text, p, func() {
			defer a.refreshUI()
			a.openRulePage(ruleMorePath)
		}))
	}
	return rows
}

func (a *app) ruleQuestionRows(p palette) []ruleRow {
	ask := func(key, title, detail string, icon *ui.SVG, flag string, open func()) ruleRow {
		return ruleRow{key: "ask-" + key, label: title, height: ruleRowTallHeight, draw: func() {
			ruleCardRow("ask-"+key, title, p, func() { defer a.refreshUI(); open() }, func() {
				iconTile(p, func() {
					if flag != "" {
						flagElement(flag, 18)
						return
					}
					ui.Icon(icon).Style(s.FontSize(14), s.TextColor(p.muted))
				})
				ruleRowText(p, title, detail)
				ruleChevron(p)
			})
		}}
	}
	rows := []ruleRow{headingRow(p, "about", "WHAT IS IT ABOUT?", true)}
	rows = append(rows, onCard(p, []ruleRow{
		ask("app", "An app", "Spotify, Telegram, a game", iconApp, "", func() { a.openRulePick("process") }),
		ask("website", "A website or service", "mybank.com, YouTube, ads", iconGlobe, "", func() { a.openRulePick("domain") }),
		ask("country", "A country", "Its websites, its addresses, or both", nil, flagFor("ir"), func() { a.openRulePage(ruleCountryPath) }),
		ask("address", "An address or port", "10.0.0.0/8, UDP 27015", iconHash, "", func() {
			a.openRulePickFor("ip", true)
		}),
	})...)
	return append(rows, linkRow("something-else", "Something else…", p, func() {
		defer a.refreshUI()
		a.openRulePage(ruleMorePath)
	}))
}

// ruleAndRow stands between two kinds, which both have to match.
func ruleAndRow(p palette, key, text string) ruleRow {
	return ruleRow{key: "and-" + key, label: text, height: 34, draw: func() {
		ui.Row().Style(s.Height(34), s.Gap(8), s.Align(s.Center)).Children(func() {
			line := func() { ui.Box().Style(s.Height(1), s.Grow(1), s.Background(p.borderDefault)) }
			line()
			ruleHeadingText(p, text).Style(s.NoShrink(true))
			line()
		})
	}}
}

func (a *app) ruleCountryRow(p palette) ruleRow {
	st := &a.rulePage
	name := countryName(st.country)
	return ruleRow{key: "country-" + st.country, label: name, height: ruleRowTallHeight, draw: func() {
		ruleCardRow("country", name, p, nil, func() {
			iconTile(p, func() { flagElement(flagFor(st.country), 18) })
			ruleRowText(p, name, "Its websites and its addresses")
			a.ruleRemoveEntry(p, name, func() { st.country = ""; st.err, st.split = "", false })
		})
	}}
}

func (a *app) ruleRemoveEntry(p palette, name string, remove func()) {
	iconButton("remove-entry", iconX, "Remove "+name, p, iconSM, variantGhost, 12).Disabled(binding(a, func() bool { return a.rulePage.busy })).OnClick(func() {
		defer a.refreshUI()
		if !a.rulePage.busy {
			remove()
		}
	})
}

// ruleEntryRows are a kind's entries on their card, with the row that adds another.
func (a *app) ruleEntryRows(p palette, k ruleKind) []ruleRow {
	st := &a.rulePage
	entries := st.entriesFor(k.key)
	all := len(entries)
	if all == 0 { // TCP or UDP, on any port
		entries, all = []string{""}, 1
	}
	folds := all > ruleEntriesShown
	if folds && !st.opened[k.key] {
		entries = entries[:ruleEntriesFolded]
	}
	rows := make([]ruleRow, 0, len(entries)+2)
	for _, v := range entries {
		rows = append(rows, a.ruleEntryRow(p, k.key, v))
	}
	if folds {
		text := fmt.Sprintf("Show %d more", all-ruleEntriesFolded)
		if st.opened[k.key] {
			text = "Show fewer"
		}
		rows = append(rows, cardLinkRow("fold-"+k.key, text, p, func() {
			defer a.refreshUI()
			if st.opened[k.key] {
				delete(st.opened, k.key)
			} else {
				st.opened[k.key] = true
			}
		}))
	}
	return append(rows, cardLinkRow("another-"+k.key, k.another, p, func() {
		defer a.refreshUI()
		a.openRulePick(k.key)
	}))
}

func (a *app) ruleEntryRow(p palette, key, v string) ruleRow {
	st := &a.rulePage
	e := ruleEntryOf(key, v)
	if key == "port" {
		switch network := strings.ToUpper(st.network()); {
		case v == "" && network == "":
			e.detail = "Over TCP or UDP"
		case v == "":
			e.title, e.detail = network, "On any port"
		case network != "":
			e.detail = network + " only"
		}
	}
	// What can be said another way opens the page where it was.
	var open func()
	switch key {
	case "domain":
		if prefix, _ := cutWebsitePrefix(v); prefix == "" || websiteModeOf(prefix) >= 0 {
			open = func() { a.openWebsiteMatch(v) }
		}
	case "port", "sourcePort", "source":
		open = func() { a.openRulePick(key) }
	}
	height := ruleRowHeight
	if e.detail != "" {
		height = ruleRowTallHeight
	}
	return ruleRow{key: key + ":" + v, label: e.title, height: height, draw: func() {
		var click func()
		if open != nil {
			click = func() { defer a.refreshUI(); open() }
		}
		ruleCardRow("entry", "Change "+e.title, p, click, func() {
			iconTile(p, func() { a.rulePicture(p, e.pic, tw(7), 18) })
			ui.DynamicOn(func() string { return a.entryTitle(key, e) }, func(title string) { ruleRowText(p, title, e.detail) })
			a.ruleRemoveEntry(p, e.title, func() {
				if v == "" {
					st.set("network", nil)
					return
				}
				st.remove(key, v)
			})
		})
	}}
}

// entryTitle is an entry's title, an app by the name it gives itself once that is read.
func (a *app) entryTitle(key string, e ruleEntry) string {
	if key == "process" && e.pic.appPath != "" {
		return a.ruleTitle(info{title: e.title, appPath: e.pic.appPath})
	}
	return e.title
}

func (a *app) ruleExtraRows(p palette) []ruleRow {
	st := &a.rulePage
	show := "Show"
	if st.showExtra {
		show = "Hide"
	}
	rows := []ruleRow{{key: "extra", label: advancedCount(len(st.extra)), height: ruleRowHeight, draw: func() {
		ruleCardRow("extra", show+" what was set in the terminal", p, func() {
			defer a.refreshUI()
			st.showExtra = !st.showExtra
		}, func() {
			ruleRowText(p, advancedCount(len(st.extra)), "")
			label(show, sizeSubhead, 16, 600, p.linkColor())
		})
	}}}
	if !st.showExtra {
		return rows
	}

	for i, line := range extraLines(st.extra) {
		rows = append(rows, ruleRow{key: fmt.Sprintf("extra-%d", i), label: line, height: 18, joined: i > 0, draw: func() {
			mono(line, sizeMicro, 14, 400, p.muted).Style(s.Padding(0, 10), s.SingleLine(true)).Selectable()
		}})
	}
	rows[len(rows)-1].height += 4
	return rows
}

// extraLines are conditions no page edits, as they are in the rule, cut to the card's width.
func extraLines(extra map[string]json.RawMessage) []string {
	const width = 42
	var out []string
	for _, key := range slices.Sorted(maps.Keys(extra)) {
		var b bytes.Buffer
		if json.Indent(&b, extra[key], "", "  ") != nil {
			b.Write(extra[key])
		}
		for i, line := range strings.Split(b.String(), "\n") {
			if i == 0 {
				line = key + ": " + line
			}
			runes := []rune(line)
			for len(runes) > width {
				out, runes = append(out, string(runes[:width])), append([]rune("  "), runes[width:]...)
			}
			out = append(out, string(runes))
		}
	}
	return out
}

// ---- under the rows ----

func (a *app) ruleEditFooter(p palette) {
	st := &a.rulePage
	ui.Column().Style(s.Padding(10, 0, 0), s.Gap(8), s.NoShrink(true)).Children(func() {
		ui.DynamicOn(binding(a, func() bool { return st.target == "" }), func(asks bool) {
			title := "GOES TO"
			if asks {
				title = "WHERE DOES IT GO?"
			}
			ruleHeadingText(p, title).Style(s.Padding(0, 2), s.MarginBottom(-2))
		})
		a.choiceButtons(p, "destination", "Where it goes", 50, a.ruleDestination, a.setRuleDestination,
			[]string{"Proxy", "Direct", "Block"}, []*ui.SVG{iconShuffle, iconDirect, iconBan}, []s.Color{p.healthy, p.direct, p.errorC})
		ui.DynamicOn(binding(a, func() serverCardKey { a.uiSubs.Get(); return a.serverCardKey() }), func(k serverCardKey) { a.ruleServerCard(p, k) })
		ui.DynamicOn(binding(a, func() string { a.uiIcons.Get(); a.uiSubs.Get(); a.uiRules.Get(); return a.ruleSentence() }), func(text string) {
			if text != "" {
				label(text, sizeCaption, 16, 400, p.text).Label("What the rule does").Style(s.Padding(0, 2))
			}
		})
		if st.original != "" {
			ui.DynamicOn(binding(a, func() bool { return st.naming }), func(editing bool) { a.ruleNameLine(p, editing) })
		}
		ui.DynamicOn(binding(a, func() string { return st.err }), func(text string) {
			if text == "" {
				return
			}
			label(text, sizeCaption, 15, 400, p.errorC).Style(s.Padding(0, 2), s.MaxLines(4))
			if st.split {
				ruleButtons(func() {
					ruleButton("add-websites", "Add websites", false, p, func() { defer a.refreshUI(); a.saveCountryPart("domain") })
					ruleButton("add-addresses", "Add addresses", false, p, func() { defer a.refreshUI(); a.saveCountryPart("ip") })
				})
			}
		})
		ui.DynamicOn(binding(a, func() bool { return st.removing }), func(removing bool) { a.ruleEditButtons(p, removing) })
	})
}

// ruleDestination is the button that holds: Proxy for a pinned server too.
func (a *app) ruleDestination() int {
	switch a.rulePage.target {
	case "":
		return -1
	case "direct":
		return 1
	case "block":
		return 2
	}
	return 0
}

// setRuleDestination answers the second question. The server picked under Proxy is kept
// while another answer is tried.
func (a *app) setRuleDestination(i int) {
	st := &a.rulePage
	if st.busy || i == a.ruleDestination() {
		return
	}
	if strings.Contains(st.target, ":") {
		st.pinned = st.target
	}
	st.target = []string{"proxy", "direct", "block"}[i]
	if i == 0 && st.pinned != "" {
		st.target = st.pinned
	}
	st.err, st.split = "", false
}

type serverCardKey struct {
	shown, pinned, lost bool
	flag, name          string
	missing             pb.MissingServer
}

func (a *app) serverCardKey() serverCardKey {
	st := &a.rulePage
	if a.ruleDestination() != 0 {
		return serverCardKey{}
	}
	k := serverCardKey{shown: true, name: "Active one"}
	if ref, ok := strings.CutPrefix(st.target, "config:"); ok {
		k.pinned, k.missing = true, st.missing
		k.flag, k.name = a.pinnedServer(ref)
		sub, cfg, _ := strings.Cut(ref, "/")
		_, known := a.subscriptions.byKey[serverKey{sub, cfg}]
		k.lost = !known && !a.serversUnknown()
		return k
	}
	if tag, ok := strings.CutPrefix(st.target, "outbound:"); ok {
		k.name = tag + " (set in the terminal)"
		return k
	}
	if srv, ok := a.active(); ok {
		_, title, _ := serverDisplay(srv)
		k.name = "Active one, " + title + " now"
	}
	return k
}

// ruleServerCard says which server the proxy is, and what happens once a picked one is gone.
func (a *app) ruleServerCard(p palette, k serverCardKey) {
	if !k.shown {
		return
	}
	row := func(key, title, value, flag string, color s.Color, path pagePath) ruleRow {
		return ruleRow{height: ruleRowHeight, draw: func() {
			ruleCardRow(key, title+": "+value, p, func() { defer a.refreshUI(); a.openRulePage(path) }, func() {
				label(title, sizeSubhead, 16, 600, p.text).Style(s.NoShrink(true))
				ui.Row().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(6), s.Align(s.Center), s.Justify(s.End)).Children(func() {
					if flag != "" {
						flagElementSize(flag, 16, 12)
					}
					label(ltr(value), sizeCaption, 16, 400, color).Style(s.SingleLine(true), s.MinWidth(0))
				})
				ruleChevron(p)
			})
		}}
	}
	color := p.muted
	if k.lost {
		color = p.degraded
	}
	rows := []ruleRow{row("rule-server", "Server", k.name, k.flag, color, ruleServerPath)}
	if k.pinned {
		what := "Block this traffic"
		if k.missing == pb.MissingServer_MISSING_SERVER_USE_SELECTED {
			what = "Use the active server"
		}
		rows = append(rows, row("rule-missing", "If it's removed", what, "", p.muted, ruleMissingPath))
	}
	ui.Column().Style(s.NoShrink(true)).Children(func() {
		for _, r := range onCard(p, rows) {
			ui.Column().Style(s.Height(r.height), s.NoShrink(true)).Children(r.draw)
		}
	})
}

// ruleNameLine is the name the command line takes. It changes only here: commands and
// setup files may say it.
func (a *app) ruleNameLine(p palette, editing bool) {
	st := &a.rulePage
	if !editing {
		ui.Row().Style(s.Padding(0, 2), s.Gap(8), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			label("Name in the terminal", sizeCaption, 16, 400, p.muted).Style(s.NoShrink(true))
			ui.DynamicOn(binding(a, func() string { return st.name }), func(name string) {
				mono(name, sizeCaption, 16, 400, p.text).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true), s.TextAlign(s.End)).Selectable()
			})
			iconButton("rename-rule", iconPencil, "Change the name", p, iconXS, variantGhost, 11).OnClick(func() {
				defer a.refreshUI()
				st.naming = !st.busy
			})
		})
		return
	}
	entry := textEntry(p, "rule-name", "Name in the terminal", &st.name, st.original, iconTerminal, p.muted, inputHeight, nil, a)
	entry.Input.AutoFocus()
	entry.Input.OnChange(func() {
		st.name = entry.Input.value.Peek()
		st.nameErr = ""
		a.refreshUI()
	})
	entry.Input.OnSubmit(func() {
		defer a.refreshUI()
		st.name = strings.TrimSpace(st.name)
		if st.nameErr = a.nameProblem(st.name); st.nameErr == "" {
			st.naming = false
		}
	})
	ui.DynamicOn(binding(a, func() string { return st.nameErr }), func(text string) {
		if text == "" {
			label("Commands and setup files that use the old name have to change too.", sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2))
			return
		}
		label(text, sizeCaption, 15, 400, p.errorC).Style(s.Padding(0, 2))
	})
}

func (a *app) ruleEditButtons(p palette, removing bool) {
	st := &a.rulePage
	busy := binding(a, func() bool { return st.busy })
	ruleButtons(func() {
		if removing {
			remove := ruleButton("confirm-editor-remove", "Remove", false, p, func() {
				if !confirmReady(st.removingAt) {
					return
				}
				defer a.refreshUI()
				st.removing = false
				a.deleteSelectedRule()
			})
			remove.Disabled(busy).Style(s.Background(p.errorSurface), s.BorderWidth(1), s.BorderColor(p.errorBorder), s.TextColor(p.errorC))
			ruleButton("keep-rule", "Keep rule", false, p, func() { defer a.refreshUI(); st.removing = false })
			return
		}
		if st.original != "" {
			trash := ui.ButtonBase().Key("delete-rule").Label("Remove rule").Tooltip("Remove rule").Style(s.Width(28), s.Height(28), s.Radius(7), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer), s.Background(p.cardHover), s.TextColor(p.muted), s.Hover(s.Background(p.cardActive), s.TextColor(p.errorC)))
			trash.Disabled(binding(a, func() bool { return st.busy || a.ruleGone() })).Children(func() { ui.Icon(iconTrash).Style(s.FontSize(14)) })
			trash.OnClick(func() {
				defer a.refreshUI()
				st.removing, st.removingAt = true, ui.Current().Now()
			})
		}
		ruleButton("cancel-rule", "Cancel", false, p, func() { defer a.refreshUI(); a.goBack() }).Disabled(busy)
		ruleButton("save-rule", "Save rule", true, p, func() {
			defer a.refreshUI()
			a.saveRule()
		}).Disabled(binding(a, func() bool { a.uiRules.Get(); return !st.savable() || a.ruleGone() }))
	})
}
