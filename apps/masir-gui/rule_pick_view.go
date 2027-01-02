package main

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// pickItem is one thing a page offers.
type pickItem struct {
	value, title, detail string
	pic                  info
}

// pickRow offers an entry: a click takes it and goes back, its box takes several. group
// keeps the keys of a list apart, where the same entry can be under two headings.
func (a *app) pickRow(p palette, key, group string, it pickItem) ruleRow {
	height := ruleRowHeight
	if it.detail != "" {
		height = ruleRowTallHeight
	}
	return ruleRow{key: group + ":" + it.value, label: it.title, height: height, draw: func() {
		on := binding(a, func() bool { return a.rulePage.has(key, it.value) })
		row := ruleCardRow("pick", "Pick "+it.title, p, func() {
			defer a.refreshUI()
			a.pickEntry(key, it.value)
		}, func() {
			iconTile(p, func() { a.rulePicture(p, it.pic, tw(7), 18) })
			ui.DynamicOn(func() string { return a.ruleTitle(info{title: it.title, appPath: it.pic.appPath}) }, func(title string) {
				ruleRowText(p, title, it.detail)
			})
			sig := ui.NewSignal(on())
			ui.Watch(on, func(v, _ bool) { sig.Set(v) })
			box := ui.CheckboxBase(sig).Key("tick").Label("Tick "+it.title).Style(s.Width(28), s.Height(28), s.Margin(0, -6, 0, 0), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer))
			box.Children(func() { checkMark(p, sig.Get) })
			box.OnChange(func() {
				defer a.refreshUI()
				a.tickEntry(key, it.value, sig.Peek())
				sig.Set(a.rulePage.has(key, it.value))
			})
		})
		row.Style(s.Dynamic(func() s.Attr {
			if on() {
				return s.Background(p.accentSurface)
			}
			return s.Of()
		}))
	}}
}

func checkMark(p palette, on func() bool) {
	mark := ui.Box().Style(s.Width(16), s.Height(16), s.Radius(4), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center))
	mark.Style(s.Dynamic(func() s.Attr {
		if on() {
			return s.Background(p.accent)
		}
		return s.Of(s.BorderWidth(1.5), s.BorderColor(p.tertiary))
	}))
	mark.Children(func() {
		ui.Show(on, func() { ui.Icon(iconCheck).Style(s.FontSize(11), s.TextColor(s.Hex("#ffffff"))) })
	})
}

// typedRow offers what the field holds.
func (a *app) typedRow(p palette, t typedRule) ruleRow {
	key := a.rulePage.pick.key
	e := ruleEntryOf(key, t.values[0])
	detail := e.detail
	switch {
	case key == "domain" && len(t.values) > 1:
		e.title, detail = fmt.Sprintf("%s and %d more", e.title, len(t.values)-1), "All of these, with their subdomains"
	case len(t.values) > 1:
		e.title, detail = fmt.Sprintf("%s and %d more", e.title, len(t.values)-1), "All of these"
	case key == "domain" && strings.HasPrefix(t.values[0], "domain:"):
		detail = "This website and its subdomains"
	case key == "process" && !t.word:
		detail = t.values[0]
	}
	return ruleRow{key: "typed", label: e.title, height: ruleRowTallHeight, draw: func() {
		ruleCardRow("typed", "Add "+e.title, p, func() {
			defer a.refreshUI()
			a.useTyped()
		}, func() {
			iconTile(p, func() { a.rulePicture(p, e.pic, tw(7), 18) })
			ruleRowText(p, e.title, detail)
			label("Add", sizeSubhead, 16, 600, p.linkColor()).Style(s.NoShrink(true))
		}).Style(s.Background(p.accentSurface))
	}}
}

// pickGroup is a heading and the card under it, or nothing without rows.
func pickGroup(p palette, rows []ruleRow, key, title string, items []ruleRow) []ruleRow {
	if len(items) == 0 {
		return rows
	}
	return append(append(rows, headingRow(p, key, title, len(rows) == 0)), onCard(p, items)...)
}

// pickFooter is under a list: what else can be picked, and Done once a box was ticked.
func (a *app) pickFooter(p palette, links func()) {
	ui.Column().Style(s.Padding(8, 0, 0), s.Gap(10), s.NoShrink(true)).Children(func() {
		if links != nil {
			ui.Row().Style(s.Padding(0, 2), s.Gap(8), s.Justify(s.SpaceBetween)).Children(links)
		}
		ui.DynamicOn(binding(a, func() bool { return a.rulePage.pick.ticked }), func(ticked bool) {
			if ticked {
				ruleButtons(func() {
					ruleButton("done", "Done", true, p, func() { defer a.refreshUI(); a.backToRule() })
				})
			}
		})
	})
}

func (a *app) pickRefused() bool { return a.typedProblem() != "" }

// heldRows are the entries the rule had as the page opened. They stay there when they are
// ticked off, to be ticked again.
func (a *app) heldRows(p palette, key string, item func(v string) pickItem) []ruleRow {
	var rows []ruleRow
	for _, v := range a.rulePage.pick.held {
		rows = append(rows, a.pickRow(p, key, "held", item(v)))
	}
	return rows
}

// ---- apps ----

type appPageKey struct {
	text    string
	rev     int
	loading bool
}

func (a *app) ruleAppView(p palette) {
	pick := &a.rulePage.pick
	apps := &a.ruleApps
	found := func() []ruleApp { return apps.matching(pick.text) }
	a.ruleLayout(p, ruleLayout{
		path: ruleAppPath, title: "Which app?", keep: true,
		top: func() {
			a.ruleField(p, "app-field", "App", "Search apps, or paste a path", &pick.text, iconSearch, a.pickRefused, func() {
				a.submitTyped(func() (string, bool) {
					if list := found(); len(list) > 0 {
						return list[0].Path, true
					}
					return "", false
				})
			})
			a.ruleProblem(p, "app-problem", a.typedProblem)
			ui.DynamicOn(binding(a, func() string { return apps.err }), func(text string) {
				if text != "" {
					topItem(func() {
						ruleWarning(p, "App list problem", text, "Try again", func() { defer a.refreshUI(); a.loadRuleApps() })
					})
				}
			})
		},
		key: func() any { return appPageKey{pick.text, apps.rev, apps.loading} },
		rows: func() []ruleRow {
			var rows []ruleRow
			item := func(v ruleApp) pickItem {
				return pickItem{value: v.Path, title: v.Name, pic: info{icon: iconApp, appPath: v.Icon}}
			}
			t := readTyped("process", pick.text)
			if len(t.values) > 0 && !t.word && t.problem == "" {
				return onCard(p, []ruleRow{a.typedRow(p, t)})
			}
			if pick.text == "" {
				rows = pickGroup(p, rows, "held", "PICKED", a.heldRows(p, "process", func(v string) pickItem {
					e := ruleEntryOf("process", v)
					return pickItem{value: v, title: e.title, detail: e.detail, pic: e.pic}
				}))
			}
			var running, all []ruleRow
			for _, v := range found() {
				if pick.text == "" && slices.Contains(pick.held, v.Path) {
					continue
				}
				if v.Running {
					running = append(running, a.pickRow(p, "process", "app", item(v)))
				} else {
					all = append(all, a.pickRow(p, "process", "app", item(v)))
				}
			}
			rows = pickGroup(p, rows, "running", "RUNNING NOW", running)
			title := "ALL APPS"
			if len(running) > 0 && pick.text != "" {
				title = "OTHER APPS"
			}
			rows = pickGroup(p, rows, "apps", title, all)
			switch {
			case apps.loading && len(apps.all) == 0:
				rows = append(rows, lineRow(p, "finding", "Finding your apps…", true))
			case len(running)+len(all) > 0:
			case pick.text != "":
				rows = append(rows, lineRow(p, "none", "No app has this name.", false))
			case apps.err == "":
				rows = append(rows, lineRow(p, "none", "No apps found. Paste a path, or choose a file.", false))
			}
			if t.word && len(t.values) > 0 {
				rows = pickGroup(p, rows, "typed", "OR A PROGRAM BY ITS NAME", []ruleRow{a.typedRow(p, t)})
			}
			return rows
		},
		footer: func() {
			a.pickFooter(p, func() {
				ruleLink("pick-executable", "Choose a file…", p, func() { defer a.refreshUI(); a.pickRuleApp(false) })
				ruleLink("pick-directory", "Choose a folder…", p, func() { defer a.refreshUI(); a.pickRuleApp(true) })
			})
		},
	})
}

// ---- websites and addresses ----

type geoPageKey struct {
	key, text string
	rev       int
	loading   bool
}

func (a *app) ruleWebsiteView(p palette) {
	a.ruleGeoLayout(p, geoPage{
		path: ruleWebsitePath, title: "Which website?", field: "Website", placeholder: "A website, a link or a service",
		loading: "Loading the website lists…", failed: "Couldn't load the website lists. You can still type a website.",
		footer: func() {
			ruleLink("part-of-name", "Match only part of a name, or a pattern…", p, func() {
				defer a.refreshUI()
				a.openWebsiteMatch("")
			})
		},
	})
}

// ruleAddressView asks for an address, and for a port in its place when the page was opened
// to ask for either.
func (a *app) ruleAddressView(p palette) {
	pick := &a.rulePage.pick
	ui.DynamicOn(binding(a, func() bool { return pick.both && pick.key == "port" }), func(port bool) {
		if port {
			a.ruleFieldLayout(p, ruleAddressPath)
			return
		}
		a.ruleGeoLayout(p, geoPage{
			path: ruleAddressPath, title: "Which address?", field: "Address", placeholder: "An address, a range or a country",
			loading: "Loading the address lists…", failed: "Couldn't load the address lists. You can still type an address.",
		})
	})
}

// addressOrPort switches the page between its two questions.
func (a *app) addressOrPort(p palette) {
	pick := &a.rulePage.pick
	if !pick.both {
		return
	}
	topItem(func() {
		a.choiceButtons(p, "address-or-port", "An address or a port", 28, func() int { return b2i(pick.key == "port") }, func(i int) {
			key := []string{"ip", "port"}[i]
			*pick = rulePickState{key: key, both: true, held: slices.Clone(a.rulePage.entriesFor(key)), network: a.rulePage.network()}
		}, []string{"An address", "A port"}, nil, nil)
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type geoPage struct {
	path                      pagePath
	title, field, placeholder string
	loading, failed           string
	footer                    func()
}

func (a *app) ruleGeoLayout(p palette, page geoPage) {
	pick := &a.rulePage.pick
	key := pick.key
	geo, catalog := a.geoState(key), geoCatalog(key)
	a.ruleLayout(p, ruleLayout{
		path: page.path, title: page.title, keep: true,
		top: func() {
			if key == "ip" {
				a.addressOrPort(p)
			}
			a.ruleField(p, "geo-field-"+key, page.field, page.placeholder, &pick.text, iconSearch, a.pickRefused, func() {
				a.submitTyped(func() (string, bool) {
					if list, _ := a.findLists(key, pick.text); len(list) > 0 {
						return catalog.prefix + list[0].code, true
					}
					return "", false
				})
			})
			a.ruleProblem(p, "geo-problem", a.typedProblem)
			ui.DynamicOn(binding(a, func() bool { return geo.err != "" }), func(failed bool) {
				if failed {
					topItem(func() {
						ruleWarning(p, "List problem", page.failed, "Try again", func() { defer a.refreshUI(); a.loadRuleGeoFor(key) })
					})
				}
			})
		},
		key:  func() any { return geoPageKey{key, pick.text, geo.rev, geo.loading} },
		rows: func() []ruleRow { return a.ruleGeoRows(p, key, page) },
		footer: func() {
			a.pickFooter(p, page.footer)
		},
	})
}

func (a *app) geoItem(key string, v ruleGeoOption) pickItem {
	it := pickItem{value: geoCatalog(key).prefix + v.code, title: v.title, detail: v.code, pic: info{flag: v.flag, icon: iconLayers}}
	if key == "domain" {
		it.pic = info{flag: v.flag, icon: iconGlobe, letter: domainLetter(v.code), site: iconSite(v.code)}
	}
	if v.count != "" {
		it.detail += " · " + v.count
	}
	return it
}

func (a *app) ruleGeoRows(p palette, key string, page geoPage) []ruleRow {
	pick, geo, prefix := &a.rulePage.pick, a.geoState(key), geoCatalog(key).prefix
	var rows []ruleRow
	options := func(group string, list []ruleGeoOption) []ruleRow {
		out := make([]ruleRow, 0, len(list))
		for _, v := range list {
			if pick.text == "" && slices.Contains(pick.held, prefix+v.code) {
				continue // it is at the top
			}
			out = append(out, a.pickRow(p, key, group, a.geoItem(key, v)))
		}
		return out
	}
	waiting := func() {
		if geo.loading && !geo.loaded {
			rows = append(rows, lineRow(p, "loading", page.loading, true))
		}
	}
	if strings.TrimSpace(pick.text) == "" {
		rows = pickGroup(p, rows, "held", "PICKED", a.heldRows(p, key, func(v string) pickItem {
			e := ruleEntryOf(key, v)
			if code, ok := strings.CutPrefix(v, prefix); ok && geo.loaded && !geo.known[code] {
				e.detail = "This list isn't in the data installed"
			}
			return pickItem{value: v, title: e.title, detail: e.detail, pic: e.pic}
		}))
		rows = pickGroup(p, rows, "popular", "POPULAR", options("popular", a.popularOptions(key)))
		if geo.loaded {
			rows = pickGroup(p, rows, "all", "ALL LISTS", options("all", geo.all))
		}
		waiting()
		return rows
	}
	t := readTyped(key, pick.text)
	if t.problem != "" {
		return nil
	}
	if len(t.values) > 0 && !t.word {
		rows = onCard(p, []ruleRow{a.typedRow(p, t)})
	}
	list, word := a.findLists(key, pick.text)
	rows = pickGroup(p, rows, "found", "LISTS WITH “"+strings.ToUpper(word)+"” IN THE NAME", options("found", list))
	waiting()
	if t.word && len(list) == 0 && !geo.loading {
		text := "No list has this in its name."
		if key == "ip" {
			text = "No country or list has this name."
		}
		rows = append(rows, lineRow(p, "none", text, false))
	}
	if t.word && len(t.values) > 0 {
		rows = pickGroup(p, rows, "typed", "OR ANY WEBSITE", []ruleRow{a.typedRow(p, t)})
	}
	return rows
}

// ---- ports and devices ----

type fieldPage struct {
	title, field, heading, placeholder, hint, use, useMany string
	icon                                                   *ui.SVG
}

var fieldPages = map[string]fieldPage{
	"port":       {"Which port?", "Port", "PORTS", "443, 1000-2000", "One or more, such as 443 or 1000-2000.", "Use this port", "Use these ports", iconHash},
	"sourcePort": {"Which port?", "Port", "PORTS ON THE CONNECTING SIDE", "5000-6000", "The port an app or a device connects from. One or more, such as 5000-6000.", "Use this port", "Use these ports", iconHash},
	"source":     {"Which device?", "Device", "ITS ADDRESS ON YOUR NETWORK", "192.168.1.20", "One or more, such as 192.168.1.20 or 192.168.1.0/24. Devices connect through Masir when you allow it in Settings.", "Use this device", "Use these devices", iconRadio},
}

func (a *app) rulePortView(p palette)       { a.ruleFieldLayout(p, rulePortPath) }
func (a *app) ruleSourcePortView(p palette) { a.ruleFieldLayout(p, ruleSourcePortPath) }
func (a *app) ruleDeviceView(p palette)     { a.ruleFieldLayout(p, ruleDevicePath) }

// ruleFieldLayout is a page with one field, which holds all of its kind, and a button that
// takes it.
func (a *app) ruleFieldLayout(p palette, path pagePath) {
	pick := &a.rulePage.pick
	f := fieldPages[pick.key]
	a.ruleLayout(p, ruleLayout{
		path: path, title: f.title,
		top: func() {
			if pick.key == "port" {
				a.addressOrPort(p)
			}
			ruleHeadingText(p, f.heading).Style(s.Padding(0, 2, 6))
			a.ruleField(p, "rule-field", f.field, f.placeholder, &pick.text, f.icon, a.pickRefused, a.useTyped)
			a.ruleProblem(p, "field-problem", a.typedProblem)
			topItem(func() { label(f.hint, sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2)) })
			if pick.key != "port" {
				return
			}
			ruleHeadingText(p, "OVER").Style(s.Padding(2, 2, 6))
			topItem(func() {
				a.choiceButtons(p, "network", "TCP or UDP", 30, func() int { return slices.Index(networkChoices, pick.network) }, func(i int) {
					pick.network = networkChoices[i]
				}, []string{"Either", "TCP", "UDP"}, nil, nil)
			})
			ui.DynamicOn(binding(a, func() bool { return pick.network != "" && strings.TrimSpace(pick.text) == "" }), func(any bool) {
				if any {
					topItem(func() {
						label("With no port, this is every "+strings.ToUpper(pick.network)+" connection.", sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2))
					})
				}
			})
		},
		footer: func() {
			ui.Box().Style(s.Height(4))
			ruleButtons(func() {
				ruleButton("cancel-pick", "Cancel", false, p, func() { defer a.refreshUI(); a.goBack() })
				ui.DynamicOn(binding(a, func() bool { return len(readTyped(pick.key, pick.text).values) > 1 }), func(many bool) {
					text := f.use
					if many {
						text = f.useMany
					}
					ruleButton("use-typed", text, true, p, func() { defer a.refreshUI(); a.useTyped() }).
						Disabled(binding(a, func() bool { return !a.typedUsable(readTyped(pick.key, pick.text)) }))
				})
			})
		},
	})
}

// ---- kinds of traffic ----

func (a *app) ruleTrafficView(p palette) {
	a.ruleLayout(p, ruleLayout{
		path: ruleTrafficPath, title: "Which kind of traffic?",
		key: func() any { return 0 },
		rows: func() []ruleRow {
			var rows []ruleRow
			for _, k := range trafficKinds {
				e := ruleEntryOf("protocol", k.key)
				rows = append(rows, a.pickRow(p, "protocol", "traffic", pickItem{value: k.key, title: e.title, detail: e.detail, pic: e.pic}))
			}
			return onCard(p, rows)
		},
		footer: func() { a.pickFooter(p, nil) },
	})
}

// ---- everything else a rule can ask ----

func (a *app) ruleMoreView(p palette) {
	st := &a.rulePage
	title := "Only when…"
	if st.asks() {
		title = "Something else"
	}
	a.ruleLayout(p, ruleLayout{
		path: ruleMorePath, title: title,
		key: func() any { return st.lead },
		rows: func() []ruleRow {
			var goes, comes []ruleRow
			for _, k := range st.unused() {
				row := ruleRow{key: k.key, label: k.when, height: ruleRowTallHeight, draw: func() {
					ruleCardRow(k.key, k.when, p, func() { defer a.refreshUI(); a.openRulePick(k.key) }, func() {
						ruleRowText(p, k.when, k.hint)
						ruleChevron(p)
					})
				}}
				if k.key == "source" || k.key == "sourcePort" {
					comes = append(comes, row)
				} else {
					goes = append(goes, row)
				}
			}
			return pickGroup(p, onCard(p, goes), "connecting", "WHO IS CONNECTING", comes)
		},
	})
}

// ---- a country ----

func (a *app) ruleCountryView(p palette) {
	pick := &a.rulePage.pick
	geo := a.geoState("ip")
	pick.key, pick.text = "", ""
	a.ruleLayout(p, ruleLayout{
		path: ruleCountryPath, title: "Which country?", keep: true,
		top: func() {
			a.ruleField(p, "country-field", "Country", "Search countries", &pick.text, iconSearch, func() bool { return false }, func() {
				if _, list := a.countryOptions(pick.text); pick.text != "" && len(list) > 0 {
					a.openCountry(list[0].code)
				}
			})
			ui.DynamicOn(binding(a, func() bool { return geo.err != "" }), func(failed bool) {
				if failed {
					topItem(func() {
						ruleWarning(p, "List problem", "Couldn't load every country. These are the ones Masir knows of.", "Try again", func() { defer a.refreshUI(); a.loadRuleGeoFor("ip") })
					})
				}
			})
		},
		key: func() any { return geoPageKey{text: pick.text, rev: geo.rev} },
		rows: func() []ruleRow {
			popular, all := a.countryOptions(pick.text)
			list := func(group string, options []ruleGeoOption) []ruleRow {
				var rows []ruleRow
				for _, v := range options {
					rows = append(rows, ruleRow{key: group + v.code, label: v.title, height: ruleRowHeight, draw: func() {
						ruleCardRow("country-"+v.code, v.title, p, func() { defer a.refreshUI(); a.openCountry(v.code) }, func() {
							iconTile(p, func() { flagElement(v.flag, 18) })
							ruleRowText(p, v.title, "")
							ruleChevron(p)
						})
					}})
				}
				return rows
			}
			if pick.text != "" && len(all) == 0 {
				return []ruleRow{lineRow(p, "none", "No country has this name.", false)}
			}
			if pick.text != "" {
				return onCard(p, list("found", all))
			}
			return pickGroup(p, pickGroup(p, nil, "popular", "POPULAR", list("popular", popular)), "all", "ALL COUNTRIES", list("all", all))
		},
	})
}

func (a *app) ruleCountryPartView(p palette) {
	pick := &a.rulePage.pick
	code := pick.country
	name := countryName(code)
	words := map[int][2]string{
		countryBoth:      {"Websites and addresses", "Makes two rules, so either one counts"},
		countrySites:     {"Websites only", "Names on the " + name + " Websites list"},
		countryAddresses: {"Addresses only", "Servers located in " + name},
	}
	a.ruleLayout(p, ruleLayout{
		path: ruleCountryPartPath, title: name,
		key: func() any { return fmt.Sprint(a.countryParts(code)) },
		rows: func() []ruleRow {
			parts := a.countryParts(code)
			if !slices.Contains(parts, pick.part) {
				pick.part = parts[0]
			}
			var rows []ruleRow
			for _, part := range parts {
				rows = append(rows, radioRow(p, fmt.Sprint("part-", part), words[part][0], words[part][1], binding(a, func() bool { return pick.part == part }), func() {
					defer a.refreshUI()
					pick.part = part
				}))
			}
			rows = append([]ruleRow{headingRow(p, "part", "WHICH PART OF IT?", true)}, onCard(p, rows)...)
			if len(parts) == 1 {
				rows = append(rows, lineRow(p, "no-list", "There is no list of its websites.", false))
			}
			return rows
		},
		footer: func() {
			ui.Box().Style(s.Height(12))
			ruleButtons(func() {
				ruleButton("cancel-country", "Cancel", false, p, func() { defer a.refreshUI(); a.goBack() })
				ruleButton("use-country", "Use "+name, true, p, func() { defer a.refreshUI(); a.useCountry() })
			})
		},
	})
}

// ---- how a website's name matches ----

func (a *app) ruleMatchView(p palette) {
	pick := &a.rulePage.pick
	problem := func() string {
		_, text, unfinished := readMatch(pick.mode, pick.name)
		if unfinished && pick.sent != pick.name {
			return ""
		}
		return text
	}
	a.ruleLayout(p, ruleLayout{
		path: ruleMatchPath, title: "How does it match?",
		top: func() {
			a.ruleField(p, "match-field", "Name or pattern", "A name, part of one, or a pattern", &pick.name, iconGlobe, func() bool { return problem() != "" }, a.useWebsiteMatch)
			a.ruleProblem(p, "match-problem", problem)
		},
		key: func() any { return 0 },
		rows: func() []ruleRow {
			var rows []ruleRow
			for i, m := range websiteModes {
				rows = append(rows, radioRow(p, fmt.Sprint("mode-", i), m.title, m.detail, binding(a, func() bool { return pick.mode == i }), func() {
					defer a.refreshUI()
					pick.mode = i
				}))
			}
			return onCard(p, rows)
		},
		footer: func() {
			ui.Box().Style(s.Height(12))
			ruleButtons(func() {
				ruleButton("cancel-match", "Cancel", false, p, func() { defer a.refreshUI(); a.goBack() })
				ruleButton("use-match", "Use this", true, p, func() { defer a.refreshUI(); a.useWebsiteMatch() }).Disabled(binding(a, func() bool {
					value, text, _ := readMatch(pick.mode, pick.name)
					return value == "" || text != ""
				}))
			})
		},
	})
}

// ---- which server ----

func (a *app) ruleServerView(p palette) {
	list := new(listState)
	a.ruleDestinationQuery = ""
	a.ruleLayout(p, ruleLayout{
		path: ruleServerPath, title: "Which server?", keep: true, list: list,
		top: func() {
			a.ruleField(p, "server-field", "Server", "Search servers", &a.ruleDestinationQuery, iconSearch, func() bool { return false }, func() {})
		},
		key:    func() any { a.uiSubs.Get(); return a.ruleServersKey() },
		rows:   func() []ruleRow { return a.ruleServerRows(p, list) },
		footer: func() { a.pickFooter(p, nil) },
	})
}

type ruleServersKey struct {
	query, active, target string
	subs, folds           uint64
	unknown, failed       bool
}

func (a *app) ruleServersKey() ruleServersKey {
	folds := &a.ruleServerFolds
	query := strings.ToLower(strings.TrimSpace(a.ruleDestinationQuery))
	folds.update(query)
	k := ruleServersKey{query: query, target: a.rulePage.target, subs: a.subsRev, folds: a.serverFoldRev, unknown: a.serversUnknown(), failed: a.serversState() == serversFailed}
	if query != "" {
		k.folds = folds.rev
	}
	if srv, ok := a.active(); ok {
		_, k.active, _ = serverDisplay(srv)
	}
	return k
}

func (a *app) ruleServerRows(p palette, list *listState) []ruleRow {
	k := a.ruleServersKey()
	folds := &a.ruleServerFolds
	items, _, _ := a.ruleDestModel.update(a, k.query, serverKey{}, false, folds)
	var rows []ruleRow
	if k.query == "" {
		detail := "Follows your choice"
		if k.active != "" {
			detail = "Follows your choice, " + k.active + " now"
		}
		rows = onCard(p, []ruleRow{radioRow(p, "active-server", "The active one", detail, binding(a, func() bool { return a.rulePage.target == "proxy" }), func() {
			defer a.refreshUI()
			a.setRuleServer("proxy")
		})})
		rows = append(rows, ruleRow{key: "gap", height: 8, draw: func() {}})
	}
	before := len(rows)
	for _, it := range items {
		if g := it.group; g != nil {
			rows = append(rows, ruleRow{key: serverItemKey(it), label: g.name, height: 28, header: true, draw: func() {
				ui.Column().Style(s.Height(28), s.Justify(s.Center), s.Background(p.listHeader), s.Margin(0, -pageInset), s.Padding(0, pageInset-4)).Children(func() {
					// No way to the subscription from here, which would leave the rule.
					a.groupHeader(p, g.id, g.name, len(g.servers), folds.collapsed(a, g.id), "Server group "+g.name, func() { folds.toggle(a, g.id) }, nil)
				})
			}})
			continue
		}
		target := "config:" + it.srv.key.sub + "/" + it.srv.key.cfg
		_, title, _ := serverDisplay(it.srv)
		rows = append(rows, ruleRow{key: serverItemKey(it), label: title, height: 41, draw: func() {
			a.serverListRow(p, it.srv, "Use "+it.srv.subName+" "+it.srv.cfg.Name, a.rulePage.target == target, true, false, it.inFavourites).OnClick(func() {
				defer a.refreshUI()
				a.setRuleServer(target)
			})
		}})
	}
	menu := serverItemMenu(items)
	list.Menu = a.serverRowMenu(func(row int) (serverKey, *pb.SubscriptionConfig) {
		if row < before {
			return serverKey{}, nil
		}
		return menu(row - before)
	})
	if len(items) == 0 {
		text := "No server has this name."
		switch {
		case k.query != "" && len(a.subscriptions.servers) > 0:
		case k.failed:
			text = "Couldn't load your servers."
		case k.unknown:
			text = serversAwaited
		default:
			text = "Add a config to pick a server of its own."
		}
		rows = append(rows, lineRow(p, "none", text, false))
	}
	return rows
}

// setRuleServer picks the server under Proxy, or the active one, and goes back.
func (a *app) setRuleServer(target string) {
	st := &a.rulePage
	if st.busy {
		return
	}
	st.target, st.pinned, st.err = target, "", ""
	a.backToRule()
}

func (a *app) ruleMissingView(p palette) {
	st := &a.rulePage
	choose := func(m pb.MissingServer, key, title, detail string) ruleRow {
		return radioRow(p, key, title, detail, binding(a, func() bool { return st.missing == m }), func() {
			defer a.refreshUI()
			st.missing = m
			a.backToRule()
		})
	}
	a.ruleLayout(p, ruleLayout{
		path: ruleMissingPath, title: "If it's removed",
		top: func() {
			topItem(func() {
				label("A server can leave its subscription when that is refreshed. Until you pick another:", sizeCaption, 15, 400, p.muted).Style(s.Padding(0, 2))
			})
		},
		key: func() any { return 0 },
		rows: func() []ruleRow {
			return onCard(p, []ruleRow{
				choose(pb.MissingServer_MISSING_SERVER_BLOCK, "missing-block", "Block this traffic", "Nothing goes out another way"),
				choose(pb.MissingServer_MISSING_SERVER_USE_SELECTED, "missing-active", "Use the active server", "It goes out like the rest of the proxy"),
			})
		},
	})
}
