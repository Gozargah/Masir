package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ruleCondition struct {
	key, title, hint string
	icon             *ui.SVG
}

var ruleConditions = []ruleCondition{
	{"process", "Applications", "One executable name or full path per line. A trailing / includes everything inside a directory.", iconApp},
	{"domain", "Websites and domains", "One entry per line: domain:example.com (with subdomains), full:example.com, regexp:… or geosite:category.", iconGlobe},
	{"ip", "IP addresses and ranges", "IP addresses, CIDR ranges or geoip:category separated by commas.", iconLayers},
	{"port", "Target ports", "Ports or ranges separated by commas, such as 80,443,1000-2000.", iconHash},
	{"network", "Network type", "Restrict the rule to TCP or UDP traffic.", iconShuffle},
	{"protocol", "Application protocols", "One protocol per line: http, tls, quic or bittorrent. Requires protocol sniffing.", iconLayers},
	{"source", "Source addresses", "Source IP addresses or CIDR ranges separated by commas.", iconLayers},
	{"sourcePort", "Source ports", "Ports or ranges separated by commas.", iconHash},
}

type rulePageState struct {
	formScroll                         *ui.ScrollState
	invalid                            bool
	loaded                             map[string]string
	raw                                map[string]json.RawMessage
	rule                               *pb.RoutingRule  // as it was opened; nil for a new one
	original, target                   string           // original is the rule's name; empty for a new one
	missing                            pb.MissingServer // once a pinned server is gone
	values                             map[string]string
	extra                              map[string]json.RawMessage
	expanded, entry, err               string
	domainMode, ipMode                 int
	reveal, revealLaidOut, revealReady bool
	revealHasTarget, revealApplied     bool
	revealAnimSettled                  bool
	revealGen, revealVHStale           int
	revealStartY, revealTargetY        float32
	revealLastVH                       float32
	conditionRevs                      map[string]*ui.Signal[uint64]
	detailsScroll                      *ui.ScrollState
	entryList, destinations            *listState
	entriesCache                       map[string]cachedRuleEntries
	editHeight                         float32
	busy, more, removing               bool
	// Its save or its removal was answered while another page was over it. Back from
	// that page passes over a page the answer would have left: the editor once saved,
	// the editor and the details once the rule is gone.
	saved, removed bool
	removingAt     time.Time // when removing began
}

type cachedRuleEntries struct {
	raw     string
	entries []string
}

func (st *rulePageState) entriesFor(key string) []string {
	v := st.values[key]
	if st.entriesCache != nil {
		if ce, ok := st.entriesCache[key]; ok && ce.raw == v {
			return ce.entries
		}
	} else {
		st.entriesCache = map[string]cachedRuleEntries{}
	}
	e := ruleEntries(key, v)
	st.entriesCache[key] = cachedRuleEntries{raw: v, entries: e}
	return e
}

func (st rulePageState) clone() rulePageState {
	c := st
	c.loaded = maps.Clone(st.loaded)
	c.raw = maps.Clone(st.raw)
	c.values = maps.Clone(st.values)
	c.extra = maps.Clone(st.extra)
	c.entriesCache = nil
	return c
}

func decodeRule(r *pb.RoutingRule) rulePageState {
	st := rulePageState{target: "proxy", missing: pb.MissingServer_MISSING_SERVER_BLOCK, values: map[string]string{}, extra: map[string]json.RawMessage{}}
	if r == nil {
		return st
	}
	st.rule = r
	st.original, st.target = r.RuleTag, r.Target
	if r.WhenMissing != pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		st.missing = r.WhenMissing
	}
	if err := json.Unmarshal([]byte(r.RuleJson), &st.extra); err != nil || st.extra == nil {
		st.invalid = true
		st.err = "This rule cannot be edited because its match data is invalid."
		return st
	}
	st.raw = maps.Clone(st.extra)
	for _, d := range ruleConditions {
		raw, ok := st.extra[d.key]
		if !ok {
			continue
		}
		var list []string
		var one string
		if json.Unmarshal(raw, &list) == nil {
			st.values[d.key] = strings.Join(list, "\n")
		} else if json.Unmarshal(raw, &one) == nil {
			st.values[d.key] = one
		} else {
			continue
		}
		delete(st.extra, d.key)
	}
	st.loaded = maps.Clone(st.values)
	return st
}
func (a *app) newRule() {
	a.ruleSession++
	a.rulePage = a.takeRuleDraft(nil)
	a.ruleDestinationQuery = ""
	a.loadRuleApps()
	a.prepareRuleGeo()
	a.openPage(ruleEditPath)
}
func (a *app) editRule(r *pb.RoutingRule) {
	a.ruleSession++
	a.rulePage = a.takeRuleDraft(r)
	a.ruleDestinationQuery = ""
	a.loadRuleApps()
	a.prepareRuleGeo()
	a.openPage(ruleEditPath)
}
func (a *app) openRule(r *pb.RoutingRule) {
	st := decodeRule(r)
	a.ruleSession++
	a.rulePage = st.clone()
	st.more = true
	a.ruleReview = st
	a.openPage(ruleDetailsPath)
}

func ruleEntries(key, value string) []string {
	split := func(r rune) bool { return r == '\n' || r == '\r' || (key != "process" && r == ',') }
	var out []string
	seen := map[string]bool{}
	var parts []string
	if key == "domain" {
		// A regex may contain commas, including repetition counts such as {1,3}.
		// Keep a regexp: matcher intact; batches of hostnames can still use commas.
		for _, line := range strings.Split(value, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "regexp:") {
				parts = append(parts, line)
			} else {
				parts = append(parts, strings.FieldsFunc(line, split)...)
			}
		}
	} else {
		parts = strings.FieldsFunc(value, split)
	}
	for _, v := range parts {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}
func validateRuleCondition(key, value string) error {
	entries := ruleEntries(key, value)
	for _, v := range entries {
		switch key {
		case "port", "sourcePort":
			parts := strings.Split(v, "-")
			if len(parts) > 2 {
				return fmt.Errorf("Use a port or range, such as 443 or 1000-2000.")
			}
			prev := 0
			for _, s := range parts {
				n, err := strconv.Atoi(s)
				if err != nil || n < 1 || n > 65535 || n < prev {
					return fmt.Errorf("Ports must be between 1 and 65535, with ranges in ascending order.")
				}
				prev = n
			}
		case "ip", "source":
			if key == "ip" && strings.HasPrefix(v, "geoip:") && len(v) > 6 {
				continue
			}
			if _, err := netip.ParseAddr(v); err != nil {
				if _, err := netip.ParsePrefix(v); err != nil {
					return fmt.Errorf("Enter a valid IP address or CIDR range.")
				}
			}
		case "network":
			if v != "tcp" && v != "udp" {
				return fmt.Errorf("Choose TCP, UDP or Any.")
			}
		case "protocol":
			if v != "http" && v != "tls" && v != "quic" && v != "bittorrent" {
				return fmt.Errorf("Choose http, tls, quic or bittorrent.")
			}
		case "domain":
			if strings.HasPrefix(v, "regexp:") {
				if _, err := regexp.Compile(strings.TrimPrefix(v, "regexp:")); err != nil {
					return fmt.Errorf("Check the domain regular expression.")
				}
				continue
			}
			if strings.ContainsAny(v, " \t/") || strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(v, "domain:"), "full:"), "geosite:")) == "" || strings.Contains(v, "://") {
				return fmt.Errorf("Enter a domain or category, such as domain:example.com or geosite:cn.")
			}
		}
	}
	return nil
}
func (st *rulePageState) matchJSON() (string, error) {
	if st.invalid {
		return "", fmt.Errorf("This rule has invalid match data and cannot be saved.")
	}
	m := map[string]json.RawMessage{}
	for k, v := range st.extra {
		m[k] = v
	}
	for _, d := range ruleConditions {
		value := st.values[d.key]
		if original, ok := st.loaded[d.key]; ok && original == value {
			m[d.key] = st.raw[d.key]
			continue
		}
		if err := validateRuleCondition(d.key, value); err != nil {
			return "", fmt.Errorf("%s: %w", d.title, err)
		}
		entries := ruleEntries(d.key, value)
		if len(entries) == 0 {
			continue
		}
		var v any = entries
		if d.key == "port" || d.key == "sourcePort" || d.key == "network" {
			v = strings.Join(entries, ",")
		}
		m[d.key], _ = json.Marshal(v)
	}
	if len(m) == 0 {
		return "", fmt.Errorf("Add at least one matching condition.")
	}
	b, err := json.Marshal(m)
	if err != nil {
		recordFailure("Encode rule", err.Error())
		return "", fmt.Errorf("This rule has invalid match data and cannot be saved.")
	}
	return string(b), nil
}
func (a *app) saveRule() {
	st := &a.rulePage
	if st.busy {
		return
	}
	if strings.TrimSpace(st.entry) != "" {
		a.addRuleConditionEntry(st.expanded)
		if st.entry != "" {
			return
		}
	}
	for _, d := range ruleConditions {
		if original, ok := st.loaded[d.key]; ok && original == st.values[d.key] {
			continue
		}
		if err := validateRuleCondition(d.key, st.values[d.key]); err != nil {
			st.expanded = d.key
			st.more = st.more || d.key == "source" || d.key == "sourcePort" || d.key == "protocol"
			st.err = err.Error()
			// The invalid filter is opened here, not through the trigger, so
			// start its reveal too; otherwise the page keeps its old height and
			// the error sits below the fold.
			st.triggerReveal()
			return
		}
	}
	match, err := st.matchJSON()
	if err != nil {
		st.err = err.Error()
		return
	}
	draft, older := st.draft(), a.ruleDraft
	original, target := st.original, st.target
	missing := pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	if strings.HasPrefix(target, "config:") {
		missing = st.missing
	}
	reviewOriginal := a.ruleReview.original
	// A new rule is named after what it matches and where it goes. A rule keeps its name
	// through an edit: commands and setup files may say it.
	var what, where string
	var taken map[string]bool
	if original == "" {
		what, where, taken = ruleSubject(match), a.ruleWhere(target), a.ruleNames()
	}
	page, session := a.path, a.ruleSession
	st.busy, st.err = true, ""
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		var err error
		name := original
		if original == "" {
			name, err = addNamedRule(ctx, a.d, what, where, taken, &pb.AddRoutingRequest{RuleJson: match, Target: target, WhenMissing: missing, Prepend: true})
		} else {
			_, err = a.d.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: original, RuleJson: &match, Target: &target, WhenMissing: missing})
		}
		a.postUI(func() {
			// The answer is the editor's own while the editor is in the history: on
			// screen, where the person may have come back to it from another page, or
			// under one. Once the panel has closed it is nobody's.
			mine := a.ruleSession == session
			current, covered := mine && a.path == page, mine && a.path != page
			if current || covered {
				st.busy = false
			}
			if err != nil {
				msg := reportError("Save rule", err, "check the rule conditions and try again")
				if current || covered {
					st.err = msg
				} else if draft != nil && (a.ruleDraft == nil || a.ruleDraft == older) {
					// What they wrote isn't saved anywhere else. A draft put aside
					// since the save is newer, and stays.
					a.ruleDraft = draft
				}
				if !current {
					a.actionError("Couldn't save the rule", msg)
				}
				return
			}
			disabled := false
			if r := a.ruleByTag(original); r != nil {
				disabled = r.Disabled
			}
			updated := &pb.RoutingRule{RuleTag: name, RuleJson: match, Target: target, WhenMissing: missing, Disabled: disabled}
			if original == "" {
				// A revision refresh may already have loaded the new rule while
				// AddRouting's completion was waiting on the UI queue.
				if a.ruleByTag(name) == nil {
					a.rules.rules = append([]*pb.RoutingRule{updated}, a.rules.rules...)
					a.ruleOrder.added(name)
				}
			} else {
				for i, r := range a.rules.rules {
					if r.RuleTag == original {
						a.rules.rules[i] = updated
						break
					}
				}
			}
			a.indexRules()
			if original != "" && (reviewOriginal == original || (a.path == ruleDetailsPath && current)) {
				a.ruleReview = decodeRule(updated)
				a.ruleReview.more = true
			}
			a.prefetchAppIcons()
			a.loadSiteIcons()
			if covered {
				a.rulePage = decodeRule(updated)
				a.rulePage.saved = true
				return
			}
			if !current {
				return
			}
			a.goBack()
			if a.path == ruleDetailsPath {
				a.rulePage = decodeRule(updated)
			}
		})
	})
}

// Keep a separate function for deletion so failures leave the review page intact.
func (a *app) deleteSelectedRule() {
	st := &a.rulePage
	if st.busy {
		return
	}
	tag := st.original
	page, session := a.path, a.ruleSession
	st.busy = true
	a.ruleOrder.removing(tag)
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		_, err := a.d.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: tag})
		a.postUI(func() {
			a.removalAnswered(&a.ruleOrder, tag, err == nil)
			mine := a.ruleSession == session // as in saveRule
			current, covered := mine && a.path == page, mine && a.path != page
			if current || covered {
				st.busy = false
			}
			if current && err != nil {
				st.err = reportError("Delete rule", err, "couldn't delete the rule. Try again")
				return
			}
			if err != nil {
				a.actionError("Couldn't remove the rule", reportError("Delete rule", err, "try again in a moment"))
				return
			}
			for i, r := range a.rules.rules {
				if r.RuleTag == tag {
					a.rules.rules = append(a.rules.rules[:i], a.rules.rules[i+1:]...)
					break
				}
			}
			a.indexRules()
			delete(a.swipes, tag)
			if covered {
				st.removed = true
				return
			}
			if !current {
				return
			}
			a.goBack()
			// Editing may have been opened from this rule's details.
			if a.path == ruleDetailsPath {
				a.goBack()
			}
		})
	})
}

func conditionSummary(key, value string) string {
	return summarizeEntries(key, ruleEntries(key, value))
}

func (st *rulePageState) conditionSummary(key string) string {
	return summarizeEntries(key, st.entriesFor(key))
}

func summarizeEntries(key string, entries []string) string {
	if len(entries) == 0 {
		return "Any"
	}
	if key == "network" && len(entries) == 2 {
		hasTCP, hasUDP := false, false
		for _, e := range entries {
			hasTCP = hasTCP || e == "tcp"
			hasUDP = hasUDP || e == "udp"
		}
		if hasTCP && hasUDP {
			return "Any"
		}
	}
	first := entries[0]
	if key == "domain" {
		first = strings.TrimPrefix(strings.TrimPrefix(first, "domain:"), "full:")
		if code, ok := strings.CutPrefix(first, "geosite:"); ok {
			first, _ = geoWebsiteTitle(code)
		}
	}
	if key == "process" {
		first = fallbackName(first)
	}
	if len(entries) > 1 {
		return fmt.Sprintf("%s +%d", first, len(entries)-1)
	}
	return first
}
func (a *app) ruleConditionsCard(p palette, editing bool, st *rulePageState, layout *ruleEditorLayout) {
	if !editing {
		cardBox(p, func() {
			for i, d := range ruleConditions {
				if i >= 5 && !st.more && st.values[d.key] == "" {
					continue
				}
				if i > 0 {
					cardDivider(p)
				}
				subscriptionInfoRow(p, d.icon, d.title, st.conditionSummary(d.key))
			}
		})
		return
	}
	acc := ui.AccordionBase()
	acc.Root.Label("Rule conditions").Style(style.Radius(cardRadius)).Style(style.Background(p.card)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault)).Style(style.Overflow(style.Clip)).Style(style.Shrink(0)).Children(func() {
		for i, d := range ruleConditions {
			if i >= 5 && !st.more && st.values[d.key] == "" {
				if layout != nil {
					layout.clearPanel(i)
				}
				continue
			}
			if i > 0 {
				cardDivider(p)
			}
			section := ui.Column().Key(d.key).Label(d.title + " section").Style(style.NoShrink(true))
			section.Children(func() {
				open := st.expanded == d.key
				item := a.ruleAccordion(acc, d.key)
				item.container = section
				row := item.Trigger.Label(d.title).Disabled(st.busy).Style(style.Height(40)).Style(style.Padding(0, 10)).Style(style.Gap(8)).Style(style.Align(style.Center)).Style(style.Cursor(style.CursorPointer))
				row.Style(style.Hover(style.Background(p.cardHover)))
				row.Children(func() {
					ui.Icon(d.icon).Style(style.FontSize(14), style.TextColor(p.muted), style.NoShrink(true))
					title := d.title
					switch d.key {
					case "domain":
						title = "Websites"
					case "ip":
						title = "IP ranges"
					case "port":
						title = "Ports"
					case "network":
						title = "Network"
					case "protocol":
						title = "Protocols"
					case "source":
						title = "Source IPs"
					case "sourcePort":
						title = "Source ports"
					}
					label(title, sizeSubhead, 16, 500, p.text).Style(style.NoShrink(true))
					ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4), style.Align(style.Center), style.Justify(style.End), style.Overflow(style.Clip)).Children(func() {
						ui.Dynamic(func() { a.uiRevision.Get(); a.uiIcons.Get(); a.ruleSelectionSummary(p, d.key, st.values[d.key]) })
					})

					ui.Icon(iconChevronRight).Style(style.FontSize(12), style.TextColor(p.tertiary)).Style(style.Rotate(func() float64 { return float64(90 * item.Progress()) }))
				})

				item.Panel(func() {
					panelTheme := ruleFormTheme(p, true)
					ui.Themed(&panelTheme).Label(d.title+" options").Style(style.Gap(8), style.NoShrink(true)).Children(func() {
						if d.key == "process" || d.key == "domain" || d.key == "ip" {
							a.ruleConditionEditor(p, d)
						} else {
							ui.Column().Style(style.Padding(10), style.Gap(8)).Children(func() { a.ruleConditionEditor(p, d) })
						}
					})
				})
				if layout != nil {
					layout.recordPanel(i, item)
					if st.reveal && open {
						layout.markReveal(i, section, item.Settled())
					}
				}
			})
		}
	})
}
func (st *rulePageState) triggerReveal() {
	st.reveal = true
	st.revealGen++
	st.revealLaidOut = false
	st.revealReady = false
	st.revealHasTarget = false
	st.revealApplied = false
	st.revealAnimSettled = false
	st.revealVHStale = 0
}

func (st *rulePageState) clearReveal() {
	st.reveal = false
	st.revealLaidOut = false
	st.revealReady = false
	st.revealHasTarget = false
	st.revealApplied = false
	st.revealAnimSettled = false
	st.revealVHStale = 0
}

func (a *app) toggleRuleAccordion(key string) {
	defer a.refreshUI()
	st := &a.rulePage
	if strings.TrimSpace(st.entry) != "" {
		a.addRuleConditionEntry(st.expanded)
		if st.entry != "" {
			return
		}
	}
	if st.expanded == key {
		st.expanded = ""
	} else {
		st.expanded = key
	}
	st.entry, st.err = "", ""
	if st.expanded != "" {
		st.triggerReveal()
	} else {
		st.clearReveal()
	}
}

func (a *app) ruleEditView(p palette) {
	st := &a.rulePage
	st.conditionRevs = make(map[string]*ui.Signal[uint64], len(ruleConditions))
	for _, d := range ruleConditions {
		st.conditionRevs[d.key] = ui.NewSignal(uint64(0))
	}
	title := "New Rule"
	if st.original != "" {
		title = "Edit Rule"
	}
	formTheme := ruleFormTheme(p, false)
	form := ui.Themed(&formTheme).Style(style.Background(style.Transparent), style.Width(style.Fill), style.Height(style.Fill))
	// Outgoing and incoming editor routes can coexist during a page slide.
	layout := &ruleEditorLayout{scroll: ui.NewScrollState(), reveal: ui.NewAnimated(0, ruleAccordionScrollAnim)}
	layout.revealActive = false
	layout.revealPanelDone = false
	st.formScroll = layout.scroll
	st.entryList, st.destinations = &layout.entries, &layout.destinations
	form.Children(func() {
		ui.Column().Ref(&layout.header).Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			a.pageHeader(p, title)
		})
		sv := ui.ScrollView().Key("rule-form").Ref(&layout.scrollView).Label("Rule form").ObserveInput(func(ev ui.InputEvent) {
			// MyGo observes the press before intercepting scrollbar thumb and
			// track input. Yield on primary presses anywhere in the form;
			// controls can still request a new reveal after their own action.
			if ev.Kind == ui.InputPointerDown && ev.Button == 0 {
				st.clearReveal()
			}
		}).OnScroll(func(ev ui.ScrollEvent) bool {
			// Yield before the next reveal write, even for a subpixel gesture
			// or one arriving before the first write. Leave scrolling to MyGo.
			if ev.DX != 0 || ev.DY != 0 {
				st.clearReveal()
			}
			return false
		})
		stepRevealScroll(st, layout, sv)
		sv.TrackScroll(layout.scroll).Style(style.Grow(1)).Style(style.Basis(0)).Style(style.MinHeight(0)).Style(style.Padding(0, pageInset, 0)).Children(func() {
			ui.Column().Ref(&layout.content).Style(style.Gap(10), style.NoShrink(true)).Children(func() {
				titled(p, "MATCH WHEN", nil, func() {
					ui.DynamicOn(binding(a, func() bool { return st.more }), func(bool) { a.ruleConditionsCard(p, true, st, layout) })
				})

				ui.DynamicOn(binding(a, func() bool { return st.more }), func(bool) {
					moreTitle := "+ more conditions"
					if st.more {
						moreTitle = "- less conditions"
					}
					more := ui.ButtonBase().Key("more-conditions").Label(moreTitle).Style(style.AlignSelf(style.Start), style.Padding(3, 0), style.Cursor(style.CursorPointer)).Disabled(binding(a, func() bool { return st.busy }))
					more.Children(func() { label(moreTitle, sizeCaption, 16, 400, p.muted) })
					more.OnClick(func() {
						if st.busy {
							return
						}
						defer a.refreshUI()
						st.more = !st.more
						if !st.more && (st.expanded == "protocol" || st.expanded == "source" || st.expanded == "sourcePort") {
							st.expanded = ""
						}
					})
				})

				label("All specified conditions must match. Entries within a condition match any.", sizeMicro, 15, 400, p.muted).Label("Rule matching explanation")
				if len(st.extra) > 0 {
					label("Additional advanced conditions are preserved.", sizeMicro, 14, 400, p.muted)
				}
				a.ruleDestinationAccordion(p, layout)

			})
		})

		ui.Column().Ref(&layout.footer).Style(style.Padding(8, pageInset, pageInset)).Style(style.Gap(8), style.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				a.uiRevision.Get()
				if st.err != "" {
					label(st.err, sizeCaption, 15, 400, p.errorC).Style(style.MaxLines(3))
				}
			})
			ui.Row().Style(style.Gap(8)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Basis(0), style.Gap(8)).Children(func() {
					ui.DynamicOn(binding(a, func() bool { return st.removing }), func(bool) {
						if st.removing {
							remove := ui.Button("Remove").Key("confirm-editor-remove").Label("Confirm remove rule").Style(style.Height(28), style.Grow(1), style.Basis(0), style.Background(p.errorSurface), style.BorderWidth(1), style.BorderColor(p.errorBorder), style.TextColor(p.errorC)).Disabled(binding(a, func() bool { return st.busy }))
							remove.OnClick(func() {
								if !confirmReady(st.removingAt) {
									return
								}
								defer a.refreshUI()
								st.removing = false
								a.deleteSelectedRule()
							})
							return
						}
						if st.original != "" {
							trash := ui.Button("").Key("delete-rule").Label("Delete rule").Tooltip("Delete rule").Style(style.Width(28), style.Height(28)).Style(style.Padding(0), style.NoShrink(true)).Disabled(binding(a, func() bool { return st.busy }))
							trash.Children(func() {
								ui.Icon(iconTrash).Style(style.FontSize(15), style.TextColor(p.muted))
							})
							trash.OnClick(func() {
								defer a.refreshUI()
								st.removing, st.removingAt = true, ui.Current().Now()
							})
						}
						ui.Button("Cancel").Key("cancel-rule").Label("Cancel rule editing").Style(style.Height(28), style.Grow(1), style.Basis(0)).Disabled(binding(a, func() bool { return st.busy })).OnClick(func() {
							defer a.refreshUI()
							a.goBack()
						})
					})
				})
				ui.Column().Style(style.Grow(1), style.Basis(0)).Children(func() {
					ui.PrimaryButton("Save rule").Key("save-rule").Label("Save rule changes").Style(style.Height(28)).Disabled(binding(a, func() bool { return st.busy })).OnClick(func() {
						defer a.refreshUI()
						a.saveRule()
					})
				})
			})
		})
	})
	measure := func() {
		layout.measurePanels(st)
		stepRevealScroll(st, layout, layout.scrollView)
		header, content, footer := layout.header.Bounds(), layout.content.Bounds(), layout.footer.Bounds()
		ready := header.H > 0 && content.H > 0 && footer.H > 0
		var measured float32
		if ready {
			measured = min(pageOf(ruleEditPath).height, float32(math.Ceil(float64(header.H+content.H+footer.H+2*panelBorderWidth()))))
		}
		if !st.reveal {
			// A filter that is open owns the height the reveal gave it, so
			// editing or resizing its form does not move the window. Once no
			// filter is open, ordinary measurement gives the editor back the
			// height it had before the reveal.
			a.syncSubpageHeight(ruleEditPath, &st.editHeight, measured, ready && st.expanded == "")
		}
		if ready {
			a.finishReveal(st, layout, header, content, footer)
		}
		if a.path == ruleEditPath {
			a.settleHeight()
		}
	}
	loop := ui.OnFrame(func(ui.Frame) bool {
		measure()
		return st.reveal || !layout.reveal.Settled() || a.pageArriving(ruleEditPath)
	})
	ui.Watch(a.uiRevision.Get, func(uint64, uint64) { loop.Start() })
	headerSize, contentSize, footerSize := layout.header.Size(), layout.content.Size(), layout.footer.Size()
	ui.Watch(func() [3]ui.Size {
		return [3]ui.Size{headerSize.Get(), contentSize.Get(), footerSize.Get()}
	}, func([3]ui.Size, [3]ui.Size) { measure() })

}

type ruleDetailsKey struct {
	tag      string
	rules    uint64
	pending  uint64
	busy     bool
	err      string
	removing bool
}

func (a *app) ruleDetailsKey() ruleDetailsKey {
	a.uiRevision.Get()
	a.uiRules.Get()
	return ruleDetailsKey{
		tag:      a.rulePage.original,
		rules:    a.rulesRev,
		pending:  a.rulePendingRev,
		busy:     a.rulePage.busy,
		err:      a.rulePage.err,
		removing: a.rulePage.removing,
	}
}

func (a *app) ruleDetailsView(p palette) {
	ui.DynamicOn(a.ruleDetailsKey, func(ruleDetailsKey) {
		a.ruleDetailsBody(p)
	})
}
func (a *app) ruleDetailsBody(p palette) {
	st := &a.rulePage
	r := a.ruleByTag(st.original)
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Rule", func() {
				if r != nil {
					iconButton("edit-rule", iconPencil, "Edit rule", p, iconSM, variantGhost, 15).OnClick(func() {
						defer a.refreshUI()
						if !st.busy {
							a.editRule(r)
						}
					})
				}
			})
		})
		if r == nil {
			label("This rule is no longer available.", sizeBody, 18, 400, p.muted).Style(style.Padding(pageInset))
			return
		}
		if st.detailsScroll == nil {
			st.detailsScroll = ui.NewScrollState()
		}
		ui.ScrollView().Key("rule-details-scroll").Label("Rule details").TrackScroll(st.detailsScroll).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Style(style.Padding(0, pageInset, 8)).Children(func() {
			ui.Column().Style(style.Gap(10), style.NoShrink(true)).Children(func() {
				a.ruleHeading(p, r)
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
					a.ruleDestinationBadge(p, r)
					enabled := !r.Disabled
					if pending := a.pend.ruleEnabled[r.RuleTag]; pending != nil {
						if on, ok := pending.get(); ok {
							enabled = on
						}
					}
					nativeSwitch("rule-enabled", "Enable rule", enabled, switchSubdued, false, st.busy, p, func(next bool) {
						defer a.refreshUI()
						a.setRuleEnabled(r.RuleTag, next)
					}, binding(a, func() bool {
						a.uiRules.Get()
						on := !r.Disabled
						if pending := a.pend.ruleEnabled[r.RuleTag]; pending != nil {
							if v, ok := pending.get(); ok {
								on = v
							}
						}
						return on
					}))
				})
				if text := missingServerText(r); text != "" {
					label(text, sizeCaption, 15, 400, p.degraded).Style(style.MaxLines(4))
				}
				if r.DisabledReason != "" {
					label(r.DisabledReason, sizeCaption, 15, 400, p.errorC)
				}
				titled(p, "MATCH WHEN", nil, func() { a.ruleConditionsCard(p, false, &a.ruleReview, nil) })
				label("All specified conditions must match.", sizeMicro, 15, 400, p.muted)
				if len(a.ruleReview.extra) > 0 {
					data, _ := json.MarshalIndent(a.ruleReview.extra, "", "  ")
					label(string(data), sizeCaption, 16, 400, p.muted).Selectable()
				}
			})
		})
		ui.Column().Style(style.Padding(8, pageInset, pageInset)).Style(style.Gap(8), style.NoShrink(true)).Children(func() {
			if st.err != "" {
				label(st.err, sizeCaption, 15, 400, p.errorC)
			}
			if !st.removing {
				button("remove-rule", "Remove rule", false, st.busy, false, p).OnClick(func() {
					defer a.refreshUI()
					st.removing, st.removingAt = true, ui.Current().Now()
				})
			} else {
				label("Remove this rule?", sizeCaption, 15, 500, p.errorC)
				button("confirm-remove-rule", "Remove", true, st.busy, st.busy, p).OnClick(func() {
					if !confirmReady(st.removingAt) {
						return
					}
					defer a.refreshUI()
					a.deleteSelectedRule()
				})
				thinButton("keep-rule", "Keep rule", false, st.busy, false, p).OnClick(func() {
					defer a.refreshUI()
					st.removing = false
				})
			}
		})
	})
}

// ruleHeading titles the Rule page as the list titles the rule's row. The name the command
// line takes is under it, small, for those who use that.
func (a *app) ruleHeading(p palette, r *pb.RoutingRule) {
	info := a.metaFor(r).info
	ui.Column().Style(style.Gap(2)).Children(func() {
		ui.DynamicOn(func() string { return a.ruleTitle(info) }, func(title string) {
			label(ltr(title), sizeTitle, 20, 600, p.text).Style(style.MaxLines(2))
		})
		if info.title == r.RuleTag && info.appPath == "" {
			return // the title is the name already
		}
		ui.Row().Style(style.Gap(tw(1))).Children(func() {
			label("CLI name", sizeMicro, 14, 400, p.muted).Style(style.NoShrink(true))
			mono(r.RuleTag, sizeMicro, 14, 400, p.muted).Style(style.MinWidth(0), style.Shrink(1), style.MaxLines(2)).Selectable()
		})
	})
}

func (a *app) ruleSelectionSummary(p palette, key, value string) {
	entries := ruleEntries(key, value)
	if len(entries) == 0 {
		label("Any", sizeCaption, 16, 400, p.muted).Style(style.SingleLine(true))
		return
	}
	if key == "process" {
		var icons []*ui.Bitmap
		for _, path := range entries[:min(3, len(entries))] {
			if !filepath.IsAbs(path) {
				break
			}
			_, bitmap := a.apps.lookupRead(strings.TrimSuffix(path, "/"), a.async, func() { a.post(func() { bump(a.uiIcons) }) })
			if bitmap == nil {
				break
			}
			icons = append(icons, bitmap)
		}
		if len(icons) > 0 {
			ui.Box().Label("Selected application icons").Style(style.Width(24+float32(len(icons)-1)*14), style.Height(24)).Style(style.NoShrink(true)).Children(func() {
				for i, bitmap := range icons {
					ui.Box().Key(i).Label(fmt.Sprintf("Selected application %d", i+1)).Style(style.Position(style.Absolute), style.Left(float32(i)*14), style.Top(0), style.Radius(6), style.Background(p.card), style.BorderWidth(1), style.BorderColor(p.borderDefault), style.Overflow(style.Clip), style.Align(style.Center), style.Justify(style.Center)).Style(style.Width(24), style.Height(24)).Children(func() { ui.Image(bitmap).Style(style.Width(24), style.Height(24)).Style(style.Margin(-3, 0, -3, 0)) })
				}
			})
			if extra := len(entries) - len(icons); extra > 0 {
				label(fmt.Sprintf("+%d", extra), sizeMicro, 16, 500, p.muted).Style(style.NoShrink(true))
			}
			return
		}
	}
	title := conditionSummary(key, entries[0])
	if key == "network" || key == "protocol" {
		title = strings.ToUpper(title)
	}
	if key == "ip" && strings.HasPrefix(entries[0], "geoip:") {
		if name, _, _, ok := humanizeGeoIP(entries[0]); ok {
			title = name
		}
	}
	label(title, sizeCaption, 16, 400, p.muted).Style(style.SingleLine(true), style.MinWidth(0), style.MaxWidth(112), style.Shrink(1))
	if len(entries) > 1 {
		label(fmt.Sprintf("+%d", len(entries)-1), sizeMicro, 16, 500, p.muted).Style(style.NoShrink(true))
	}
}

var ruleDestinationPanelIndex = len(ruleConditions)

// ruleAccordionScrollAnim matches MyGo's Collapsible 200ms EaseOut open/close curve
// so accordion height transitions and scroll centering move in lockstep.
var ruleAccordionScrollAnim = ui.Animation{Duration: 200 * time.Millisecond}

type rulePanelState struct {
	part     *ruleAccordionPart
	handle   ui.Element
	host     ui.Element
	mounted  bool
	open     bool
	laidOutH float32
}

// Each route owns the handles used to measure its committed layout.
type ruleEditorLayout struct {
	reveal                              *ui.Animated
	revealGen                           int
	header, content, footer, scrollView ui.Element
	scroll                              *ui.ScrollState
	entries, destinations               listState

	panels          []rulePanelState
	revealContainer ui.Element
	revealIndex     int
	revealActive    bool
	revealPanelDone bool
}

func (l *ruleEditorLayout) panelAt(index int) *rulePanelState {
	for len(l.panels) <= index {
		l.panels = append(l.panels, rulePanelState{})
	}
	return &l.panels[index]
}

func (l *ruleEditorLayout) clearPanel(index int) {
	ps := l.panelAt(index)
	ps.mounted = false
	ps.open = false
	ps.laidOutH = 0
}

// recordPanel keeps each collapsible panel's part, so the editor can measure
// the height the panel actually takes in the content and its full natural
// height on the first laid-out frame while it opens or closes.
func (l *ruleEditorLayout) recordPanel(index int, item *ruleAccordionPart) {
	l.panelAt(index).part = item
}
func (l *ruleEditorLayout) measurePanels(st *rulePageState) {
	l.revealActive = false
	for i := range l.panels {
		ps := &l.panels[i]
		item := ps.part
		if item == nil {
			continue
		}
		ps.open = item.open.Peek()
		p := item.progress.Peek()
		if !item.inner.Valid() {
			ps.mounted = false
			continue
		}
		ps.handle, ps.host = item.inner, item.host
		ps.mounted = true
		// The clipped host is the height the panel actually takes in the
		// content. Using it, rather than the previous frame's progress,
		// keeps the final geometry steady while the panel animates.
		ps.laidOutH = 0
		if ps.host.Valid() {
			ps.laidOutH = ps.host.Bounds().H
		}
		if st.reveal && ps.open && item.key == st.expanded {
			l.markReveal(i, item.container, p >= 1)
		}
	}
}

func (l *ruleEditorLayout) markReveal(index int, container ui.Element, done bool) {
	l.revealActive = true
	l.revealIndex = index
	l.revealContainer = container
	l.revealPanelDone = done
}

func stepRevealScroll(st *rulePageState, layout *ruleEditorLayout, sv ui.Element) {
	if !st.reveal {
		return
	}
	targetP := float32(0)
	if st.revealReady {
		targetP = 1
	}
	if layout.revealGen != st.revealGen {
		layout.revealGen = st.revealGen
		layout.reveal.Jump(0)
	}
	layout.reveal.Set(targetP)
	p := layout.reveal.Peek()
	st.revealAnimSettled = st.revealReady && p >= 1
	if layout.revealActive {
		if part := layout.panelAt(layout.revealIndex).part; part != nil {
			p = max(p, part.progress.Peek())
		}
	}
	if !st.revealHasTarget {
		return
	}
	desired := st.revealStartY + (st.revealTargetY-st.revealStartY)*p
	clamped := desired
	if abs32(st.revealTargetY-st.revealStartY) > 0.5 || st.revealApplied {
		sv.ScrollTo(0, clamped)
		st.revealApplied = true
	}
}

func (a *app) finishReveal(st *rulePageState, layout *ruleEditorLayout, header, content, footer ui.Rect) {
	c := ui.Current()
	if !st.reveal {
		return
	}
	if !layout.revealActive {
		st.clearReveal()
		return
	}
	if !st.revealLaidOut {
		st.revealLaidOut = true
		c.Post(a.refreshUI)
		return
	}
	scrollView := layout.scrollView.Bounds()
	cb := layout.revealContainer.Bounds()
	k := layout.revealIndex
	ps := layout.panelAt(k)
	var bodyH float32
	if ps.mounted {
		bodyH = ps.handle.Bounds().H
	}
	if cb.H <= 0 || content.H <= 0 || bodyH <= 0 {
		c.Post(a.refreshUI)
		return
	}
	var closingAbove, closingTotal float32
	for j := range layout.panels {
		if j == k || layout.panels[j].open {
			continue
		}
		h := layout.panels[j].laidOutH
		closingTotal += h
		if j < k {
			closingAbove += h
		}
	}
	unexpandedSelf := max(0, bodyH-ps.laidOutH)

	chromeH := header.H + footer.H + 2*panelBorderWidth()
	finalYTop := (cb.Y - content.Y) - closingAbove
	finalH := cb.H + unexpandedSelf
	finalContentH := content.H - closingTotal + unexpandedSelf

	vh := scrollView.H
	finalEditH := min(pageOf(ruleEditPath).height, float32(math.Ceil(float64(finalContentH+chromeH))))
	finalVH := max(0, finalEditH-chromeH)
	if a.onHeight == nil && vh > 0 {
		finalVH = vh
	}

	finalMaxY := max(0, finalContentH-finalVH)
	if layout.revealPanelDone && abs32(finalMaxY-layout.scroll.MaxY()) <= 1.5 {
		finalMaxY = layout.scroll.MaxY()
	}
	var finalTargetY float32
	if finalH > finalVH {
		finalTargetY = min(finalYTop, finalMaxY)
	} else {
		finalTargetY = min(max(0, finalYTop+(finalH-finalVH)/2), finalMaxY)
	}

	if layout.revealPanelDone && abs32(finalTargetY-finalMaxY) <= 1.5 {
		finalTargetY = finalMaxY
	}
	// Take the page's final height from the reveal's own final geometry, so
	// the window and the scroll viewport are sized before the scroll lands.
	st.editHeight = finalEditH
	if a.path == ruleEditPath {
		a.toHeight = finalEditH
	}
	if !st.revealHasTarget {
		st.revealStartY = layout.scroll.Y()
		st.revealTargetY = finalTargetY
		st.revealHasTarget = true
	}
	wasReady := st.revealReady
	st.revealReady = true

	vhSettled := finalVH <= 0 || abs32(vh-finalVH) <= 1.5
	if !vhSettled && a.motion.settled() {
		if abs32(vh-st.revealLastVH) <= 0.5 {
			st.revealVHStale++
		} else {
			st.revealVHStale = 0
		}
		st.revealLastVH = vh
		if st.revealVHStale >= 2 {
			vhSettled = true
		}
	} else {
		st.revealLastVH = vh
		st.revealVHStale = 0
	}

	expectedFinalY := min(st.revealTargetY, finalMaxY, max(0, layout.scroll.MaxY()))
	scrolled := abs32(st.revealTargetY-st.revealStartY) <= 0.5 || (st.revealApplied && abs32(layout.scroll.Y()-expectedFinalY) <= 0.5)

	if st.revealAnimSettled && layout.revealPanelDone && a.motion.settled() && vhSettled && scrolled {
		st.clearReveal()
		return
	}
	if !wasReady || (st.revealAnimSettled && layout.revealPanelDone && a.motion.settled()) {
		c.Post(a.refreshUI)
	}
}
