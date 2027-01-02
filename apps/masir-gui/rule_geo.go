package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ruleGeoOption struct {
	code, title, titleKey, flag, search, count string
}

type ruleGeoState struct {
	all, filtered                    []ruleGeoOption
	known                            map[string]bool
	selected                         map[string]bool
	query, lastQuery, lastMatch, err string
	loading, loaded, dirty           bool
	list                             listState
}

func geoWebsiteTitle(code string) (string, string) {
	title, flag, _, ok := humanizeGeosite("geosite:" + code)
	if !ok {
		title = rulename.Topic(strings.TrimPrefix(code, "category-"))
	}
	return title, flag
}

func geoWebsiteOption(code string, count uint32) ruleGeoOption {
	title, flag := geoWebsiteTitle(code)
	v := ruleGeoOption{code: code, title: title, flag: flag}
	v.titleKey = strings.ToLower(title)
	v.search = strings.ToLower(title + " " + code + " geosite:" + code)
	if count > 0 {
		if count > 1 {
			v.count = fmt.Sprintf("%d domains", count)
		} else {
			v.count = "1 domain"
		}
	}
	return v
}

// Website and IP catalogs share selection, search and list rendering, while
// keeping independent queries and asynchronous cache state.
type ruleGeoCatalog struct {
	key, prefix, title, noun, search string
	kind                             pb.GeoKind
}

func geoCatalog(key string) ruleGeoCatalog {
	if key == "ip" {
		return ruleGeoCatalog{"ip", "geoip:", "GeoIP list", "GeoIP lists", "Search country or GeoIP category…", pb.GeoKind_GEO_KIND_IP}
	}
	return ruleGeoCatalog{"domain", "geosite:", "Website list", "website lists", "Search category or website…", pb.GeoKind_GEO_KIND_SITE}
}

func (a *app) geoState(key string) *ruleGeoState {
	if key == "ip" {
		return &a.ruleGeoIP
	}
	return &a.ruleGeo
}

func geoCatalogOption(key, code string, count uint32) ruleGeoOption {
	if key != "ip" {
		return geoWebsiteOption(code, count)
	}
	title, flag, _, ok := humanizeGeoIP("geoip:" + code)
	if !ok {
		title = rulename.Topic(code)
	}
	v := ruleGeoOption{code: code, title: title, flag: flag, titleKey: strings.ToLower(title)}
	v.search = strings.ToLower(title + " " + code + " geoip:" + code)
	if count == 1 {
		v.count = "1 range"
	} else if count > 1 {
		v.count = fmt.Sprintf("%d ranges", count)
	}
	return v
}

// Cache metadata across editors, but revalidate on opening: the daemon already
// indexes installed files by modification time and size. No geo data enters a frame.
func (a *app) prepareRuleGeo() {
	for _, key := range []string{"domain", "ip"} {
		st := a.geoState(key)
		st.query, st.dirty = "", true
		a.loadRuleGeoFor(key)
	}
}

func (a *app) loadRuleGeo() { a.loadRuleGeoFor("domain") }

func (a *app) loadRuleGeoFor(key string) {
	catalog := geoCatalog(key)
	st := a.geoState(key)
	if st.loading {
		return
	}
	st.loading, st.err = true, ""
	d := a.d
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		res, err := d.ListGeoCategories(ctx, &pb.ListGeoCategoriesRequest{Kind: catalog.kind})
		var all []ruleGeoOption
		known := map[string]bool{}
		if err == nil && res != nil {
			for _, cat := range res.Categories {
				code := strings.ToLower(strings.TrimSpace(cat.Code))
				if code == "" || known[code] {
					continue
				}
				known[code] = true
				all = append(all, geoCatalogOption(key, code, cat.Entries))
			}
			slices.SortFunc(all, func(a, b ruleGeoOption) int {
				if title := strings.Compare(a.titleKey, b.titleKey); title != 0 {
					return title
				}
				return strings.Compare(a.code, b.code)
			})
		}
		a.postUI(func() {
			st.loading = false
			if err != nil {
				recordFailure("Load geo categories", err.Error())
				st.err = "Couldn't load " + catalog.noun + ". Try refreshing the list."
				return
			}
			st.all, st.known, st.loaded, st.dirty = all, known, true, true
		})
	})
}

// Only recompute on a query, selection or catalog change, never on a paint frame.
func (a *app) filterRuleGeo() { a.filterRuleGeoFor("domain") }

func (a *app) filterRuleGeoFor(key string) {
	catalog := geoCatalog(key)
	st := a.geoState(key)
	match := a.rulePage.values[key]
	if !st.dirty && st.query == st.lastQuery && st.lastMatch == match {
		return
	}
	st.selected = map[string]bool{}
	var selectedCodes []string
	for _, entry := range ruleEntries(key, match) {
		if code, ok := strings.CutPrefix(entry, catalog.prefix); ok {
			st.selected[code] = true
			selectedCodes = append(selectedCodes, code)
		}
	}
	q := strings.ToLower(strings.TrimSpace(st.query))
	q = strings.TrimPrefix(q, catalog.prefix)
	st.filtered = st.filtered[:0]
	add := func(v ruleGeoOption) {
		if strings.Contains(v.search, q) {
			st.filtered = append(st.filtered, v)
		}
	}
	for _, v := range st.all {
		add(v)
	}
	// Old or manually entered categories remain removable even after a geo update.
	for _, code := range selectedCodes {
		if !st.known[code] {
			add(geoCatalogOption(key, code, 0))
		}
	}
	rank := func(v ruleGeoOption) int {
		title := v.titleKey
		if v.code == q || title == q {
			return 0
		}
		if strings.HasPrefix(v.code, q) || strings.HasPrefix(title, q) {
			return 1
		}
		return 2
	}
	slices.SortStableFunc(st.filtered, func(a, b ruleGeoOption) int { return rank(a) - rank(b) })
	if st.query != st.lastQuery {
		st.list.ScrollTo(0, style.Start)
	}
	st.lastQuery, st.lastMatch, st.dirty = st.query, match, false
	st.list.Key = func(i int) any {
		if i < 0 || i >= len(st.filtered) {
			return nil
		}
		return st.filtered[i].code
	}
	st.list.Label = func(i int) string {
		if i < 0 || i >= len(st.filtered) {
			return ""
		}
		return st.filtered[i].title
	}
}

func (a *app) ruleGeoEditor(p palette, d ruleCondition) {
	catalog := geoCatalog(d.key)
	st := a.geoState(d.key)
	panelBar(p, func() { searchInput("geo-search", &st.query, catalog.search, p, a) }, func() {
		iconButton("retry-geo", iconRefresh, "Refresh "+catalog.noun, p, iconMD, variantSubtle, 12).OnClick(func() {
			defer a.refreshUI()
			if !st.loading {
				a.loadRuleGeoFor(d.key)
			}
		})
	})

	ui.Dynamic(func() {
		a.uiRevision.Get()
		a.filterRuleGeoFor(d.key)
		ui.Column().Label(catalog.title+" results").Style(style.Height(rulePickerListHeight), style.NoShrink(true)).Children(func() {
			if len(st.filtered) > 0 {
				containListScroll(indexedList(&st.list, len(st.filtered), func(i int) { a.ruleGeoRow(p, d.key, st.filtered[i]) })).Label(catalog.title+" choices").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Padding(4, 6), style.Gap(3)).ScrollbarInsets(style.Pad(0, 1, 0))
				return
			}
			ui.Column().Style(style.Grow(1), style.Padding(12), style.Gap(6), style.Justify(style.Center), style.Align(style.Center)).Children(func() {
				message := "No " + catalog.noun + " installed. Try refreshing the list."
				switch {
				case st.loading && !st.loaded:
					ui.Spinner().Style(style.Width(14), style.Height(14))
					message = "Loading " + catalog.noun + "…"
				case st.err != "":
					message = st.err
				case st.query != "":
					message = "No matching " + catalog.noun + "."
				}
				label(message, sizeCaption, 16, 400, p.muted).Style(style.TextAlign(style.Center))
			})
		})
		if st.err != "" && len(st.filtered) > 0 {
			label(st.err, sizeCaption, 16, 400, p.errorC).Style(style.Padding(6, 10))
		}
	})
}

func (a *app) ruleGeoRow(p palette, key string, v ruleGeoOption) {
	catalog := geoCatalog(key)
	st := a.geoState(key)
	selected := ui.NewSignal(st.selected[v.code])
	row := ui.ToggleBase(selected).Key(v.code).Label("Select "+strings.ToLower(catalog.title)+" "+v.code).Disabled(binding(a, func() bool { return a.rulePage.busy })).Style(style.Padding(6), style.Gap(8), style.Radius(6), style.Align(style.Center), style.BorderWidth(1), style.BorderColor(style.Transparent), style.Cursor(style.CursorPointer))
	row.Style(style.Dynamic(func() style.Attr {
		if selected.Get() {
			return style.Of(style.Background(p.accentSurface), style.BorderWidth(1), style.BorderColor(p.borderFocus))
		}
		return style.Hover(style.Background(p.cardHover))
	}))
	row.Children(func() {
		iconTile(p, func() {
			if v.flag != "" {
				flagElement(v.flag, 18)
			} else {
				glyph := iconGlobe
				if key == "ip" {
					glyph = iconLayers
				}
				ui.Icon(glyph).Style(style.FontSize(14), style.TextColor(p.muted))
			}
		})
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Justify(style.SpaceBetween)).Children(func() {
				label(v.title, sizeBody, 16, 500, p.text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true))
				label(v.count, sizeMicro, 14, 400, p.muted).Style(style.NoShrink(true), style.SingleLine(true))
			})
			code := catalog.prefix + v.code
			if st.loaded && !st.known[v.code] {
				code += " · Not installed"
			}
			label(code, sizeMicro, 14, 400, p.muted).Style(style.SingleLine(true))
		})
		ui.Show(selected, func() { ui.Icon(iconCheck).Style(style.FontSize(12), style.TextColor(p.accent), style.NoShrink(true)) })
	})
	row.OnChange(func() {
		defer a.refreshUI()
		if a.rulePage.busy {
			selected.Set(st.selected[v.code])
			return
		}
		entries := ruleEntries(key, a.rulePage.values[key])
		value := catalog.prefix + v.code
		if selected.Get() {
			entries = append(entries, value)
		} else {
			entries = slices.DeleteFunc(entries, func(s string) bool { return s == value })
		}
		a.rulePage.values[key] = strings.Join(entries, "\n")
	})
}
