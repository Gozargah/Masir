package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// serverPickerKey is what decides the picker's rows. Latency, traffic and
// status samples are read by bindings inside the rows, not here, so a status
// tick that only changes traffic does not rebuild the list or its tooltips.
type serverPickerKey struct {
	query     string
	rows      uint64
	folds     uint64
	active    serverKey
	hasActive bool
	movable   bool
	unknown   bool
	fastest   bool // the list ends with the fastest-server area
}

func (a *app) serverPickerKey() serverPickerKey {
	a.uiRevision.Get()
	a.uiSubs.Get()
	a.uiStatus.Get()
	a.uiLatency.Get() // a search for the fastest server starts and ends with it
	query := strings.ToLower(strings.TrimSpace(a.query))
	a.mainServerFolds.update(query)
	foldRev := a.serverFoldRev
	if query != "" {
		foldRev = a.mainServerFolds.rev
	}
	active, ok := a.activeKey()
	return serverPickerKey{query: a.query, rows: a.serverRowsRev, folds: foldRev, active: active, hasActive: ok, movable: a.movableServers, unknown: a.serversUnknown(), fastest: a.showsFastest()}
}

func (a *app) serverPicker(p palette) {
	panelBar(p, func() { searchInput("server-search", &a.query, "Search servers…", p, a) }, func() {
		ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
			// Only the busy state changes this button. Results bump uiLatency
			// once per node; rebuilding on each would drop its tooltip and
			// restart its hover while the test is running.
			ui.DynamicOn(func() bool {
				a.uiLatency.Get()
				return len(a.testing) > 0
			}, func(busy bool) {
				iconButton("test-all", iconZap, map[bool]string{true: "Testing latency...", false: "Test Latency (All nodes)"}[busy], p, iconMD, variantSubtle, 12).OnClick(func() {
					if !busy {
						a.testServers()
					}
				})
			})
		})
	})
	ui.DynamicOn(a.serverPickerKey, func(serverPickerKey) { a.serverPickerRows(p) })
}

func (a *app) serverPickerRows(p palette) {

	if a.lastServerQuery == "" && a.query != "" {
		saved := a.query
		a.query = ""
		a.rememberListScroll(sectionServers)
		a.query = saved
	}
	query := strings.ToLower(strings.TrimSpace(a.query))
	folds := &a.mainServerFolds
	active, _ := a.activeKey()
	items, _, hasServers := a.mainServerModel.update(a, query, active, true, folds)
	a.serverItems = items
	rows := len(items)
	if a.showsFastest() {
		rows++
	}

	height := a.serverListH
	if height <= 0 {
		height = maxMainListHeight
	}
	if !hasServers {
		ui.Column().Key("server-empty").Style(style.Height(height)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(tw(1))).Children(func() {
				if a.serversUnknown() {
					label(serversAwaited, sizeSubhead, 18, 500, p.muted)
					return
				}
				label("No matching servers", sizeSubhead, 18, 500, p.muted)
				label("Try a different search term", sizeMicro, 14, 400, p.tertiary)
			})
			if a.showsFastest() { // a search under way, which can still be stopped
				ui.Column().Style(style.Padding(0, tw(1.5), 0, tw(1)), style.NoShrink(true)).Children(func() { a.fastestArea(p) })
			}
		})
		return
	}
	queryCleared := a.query == "" && a.lastServerQuery != ""
	if a.query != "" && a.query != a.lastServerQuery {
		a.serversList.ScrollTo(0, style.Start)
	}
	a.lastServerQuery = a.query
	if a.scrollToSubID != "" && len(items) > 0 {
		target := -1
		for i, it := range items {
			if it.group != nil && it.group.id == a.scrollToSubID {
				target = i
				break
			}
		}
		if target >= 0 {
			a.serversList.ScrollTo(target, style.Start)
			a.serverScrollRow = target
			a.serverScrollKey = serverItemKey(items[target])
			a.lastServerTop = target
			a.serverScrollRestored = true
		}
	} else if a.open == sectionServers && (!a.serverScrollRestored || queryCleared) && len(items) > 0 {
		target := findServerScrollRow(items, a.serverScrollKey, a.serverScrollRow)
		a.serversList.restorePosition(target)
		a.serverScrollRestored = true
		a.lastServerTop = target
	}
	a.reorderServers(p, items)
	a.serversList.Menu = a.serverRowMenu(serverItemMenu(items))
	list := containListScroll(indexedList(&a.serversList, rows, func(i int) {
		if a.isFastestArea(i) {
			a.fastestArea(p)
			return
		}
		it := a.serverItems[i]
		if it.group != nil {
			g := it.group
			var openDetails func()
			if g.id != customGroupID && g.id != favouritesGroupID && !a.isLocal(g.id) {
				openDetails = func() { a.openSubscription(g.id) }
			}
			ui.Column().Style(style.Background(p.listHeader), style.Margin(0, -tw(1.5), 0, -tw(1))).Children(func() {
				a.groupHeader(p, g.id, g.name, len(g.servers), folds.collapsed(a, g.id), "Server group "+g.name, func() { folds.toggle(a, g.id) }, openDetails)
			})
			return
		}
		if it.inFavourites {
			a.favouriteServerItem(p, it.srv)
		} else {
			a.serverItem(p, it.srv)
		}
	})).Style(style.Padding(0, tw(1.5), 0, tw(1)), style.Gap(2), style.NoShrink(true))
	if a.query == "" {
		list.Style(style.MaxHeight(maxMainListHeight))
		ui.Watch(list.Size().Get, func(v, _ ui.Size) {
			if v.Height > 0 {
				a.serverListH = v.Height
			}
		})
	} else {
		list.Style(style.Height(height))
	}
	presented := false
	ui.OnFrame(func(ui.Frame) bool { presented = true; return false })
	ui.Watch(func() float32 { return a.serversList.scroll.Y() }, func(float32, float32) {
		if !presented {
			return
		}
		first, last := a.serversList.Visible()
		if a.menu.open {
			a.closeMenu()
		}
		if a.scrollToSubID != "" {
			for i, it := range a.serverItems {
				if it.group != nil && it.group.id == a.scrollToSubID && first <= i && i < last {
					a.scrollToSubID = ""
					break
				}
			}
		}

		if first >= 0 && last >= first && a.serverScrollRestored && a.query == "" {
			if a.lastServerTop >= 0 && first != a.lastServerTop {
				a.lastServerTop = first
				a.serverScrollRow = first
				if first < len(a.serverItems) {
					a.serverScrollKey = serverItemKey(a.serverItems[first])
				}
				a.saveGUISettingsDebounced()
			} else if a.lastServerTop < 0 {
				a.lastServerTop = first
			}
		}

	})

}

func (a *app) subscriptionLastError(id string) string {
	if msg := a.subscriptions.errors[id]; msg != "" {
		return msg
	}
	for _, sub := range a.subscriptions.subscriptions {
		if sub.Id == id && sub.LastError != "" {
			return sub.LastError
		}
	}
	return ""
}

// serverListModel caches the grouped/filtered server list rows and measured height
// across frames until subscriptions, search query, active selection, or folds change.
type serverListModel struct {
	items   []serverListItem
	height  float32
	hasAny  bool
	built   bool
	rev     uint64
	favRev  uint64
	query   string
	active  serverKey
	foldRev uint64
	src     []server
}

func (m *serverListModel) update(a *app, query string, active serverKey, keepActive bool, folds *serverSearchFolds) ([]serverListItem, float32, bool) {
	foldState := a.serverFoldRev
	if query != "" {
		foldState = folds.rev
	}
	sameSrc := slices.EqualFunc(m.src, a.subscriptions.servers, func(x, y server) bool { return x.key == y.key })
	if m.built && m.rev == a.serverRowsRev && m.favRev == a.favouritesRev && m.query == query && (!keepActive || m.active == active) && m.foldRev == foldState && sameSrc {
		return m.items, m.height, m.hasAny
	}
	servers := a.serversMatching(query)
	groups := orderedGroups(servers)
	items := make([]serverListItem, 0, len(servers)+len(groups)+1)
	height := float32(8)
	if favs := a.favouriteServersFrom(servers); len(favs) > 0 {
		g := &serverGroup{id: favouritesGroupID, name: "Favourites", servers: favs}
		items = append(items, serverListItem{group: g})
		height += 30
		collapsed := folds.collapsed(a, g.id)
		for place, s := range favs {
			switch {
			case !collapsed:
				items = append(items, serverListItem{srv: s, inFavourites: true, in: g, place: place})
			case keepActive && s.key == active:
				items = append(items, serverListItem{srv: s, inFavourites: true})
			default:
				continue
			}
			height += 38
		}
	}
	for i := range groups {
		g := &groups[i]
		items = append(items, serverListItem{group: g})
		height += 30
		collapsed := folds.collapsed(a, g.id)
		for place, s := range g.servers {
			switch {
			case !collapsed && g.id != customGroupID:
				items = append(items, serverListItem{srv: s, in: g, place: place})
			case !collapsed || (keepActive && s.key == active):
				items = append(items, serverListItem{srv: s})
			default:
				continue
			}
			height += 38
		}
	}
	height += float32(max(0, len(items)-1)) * 3
	m.items = items
	m.height = height
	m.hasAny = len(servers) > 0
	m.built = true
	m.rev = a.serverRowsRev
	m.favRev = a.favouritesRev
	m.query = query
	m.active = active
	m.foldRev = foldState
	m.src = a.subscriptions.servers
	return m.items, m.height, m.hasAny
}

func serverItemKey(it serverListItem) string {
	if it.group != nil {
		return "g:" + it.group.id
	}
	if it.inFavourites {
		return "f:" + it.srv.key.sub + ":" + it.srv.key.cfg
	}
	return "s:" + it.srv.key.sub + ":" + it.srv.key.cfg
}

func findServerScrollRow(items []serverListItem, key string, savedRow int) int {
	if key != "" {
		for i, it := range items {
			if serverItemKey(it) == key {
				return i
			}
		}
		if strings.HasPrefix(key, "s:") {
			parts := strings.SplitN(key[2:], ":", 2)
			if len(parts) > 0 {
				groupKey := "g:" + parts[0]
				for i, it := range items {
					if serverItemKey(it) == groupKey {
						return i
					}
				}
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

type serverGroup struct {
	id      string
	name    string
	servers []server
}

// serverListItem is one row of the server picker: a subscription's header, or a server.
type serverListItem struct {
	group        *serverGroup
	srv          server
	inFavourites bool
	// in is the server's group, a subscription's or Favourites, when all of it is listed,
	// and place where the server is in it: what dragging a row needs.
	in    *serverGroup
	place int
}

// orderedGroups gathers servers by subscription, in the order the subscriptions come.
func orderedGroups(servers []server) []serverGroup {
	var out []serverGroup
	idx := map[string]int{}
	for _, s := range servers {
		name := s.subName
		if name == "" {
			name = "Custom Outbounds"
		}
		subID := s.key.sub
		if subID == "" {
			subID = customGroupID
		}
		i, ok := idx[subID]
		if !ok {
			i = len(out)
			idx[subID] = i
			out = append(out, serverGroup{id: subID, name: name})
		}
		out[i].servers = append(out[i].servers, s)
	}
	return out
}

// Search initially reveals matching servers. Folds made while searching
// apply to that search and leave the saved subscription folds intact.
type serverSearchFolds struct {
	query  string
	groups map[string]bool
	rev    uint64
}

func (f *serverSearchFolds) update(query string) {
	if f.query != query {
		f.query = query
		f.groups = nil
		f.rev++
	}
}

func (f *serverSearchFolds) collapsed(a *app, id string) bool {
	if f.query == "" {
		return a.isGroupCollapsed(id)
	}
	return f.groups[id]
}

func (f *serverSearchFolds) toggle(a *app, id string) {
	if f.query == "" {
		a.toggleGroupCollapse(id)
		return
	}
	if f.groups == nil {
		f.groups = make(map[string]bool)
	}
	f.groups[id] = !f.groups[id]
	f.rev++
}

func (a *app) groupHeader(p palette, id, title string, countServers int, collapsed bool, headerLabel string, toggle, openDetails func()) {
	ui.Column().Label(headerLabel).Style(style.Background(p.listHeader), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Padding(tw(0.75), tw(4), tw(0.75), tw(2)), style.Gap(tw(1.5)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			drawTitle := func() {
				label(strings.ToUpper(ltr(title)), sizeMicro, 18, 600, p.muted).Style(style.LetterSpacing(0.5), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			}
			n := fmt.Sprintf("%d nodes", countServers)
			if countServers == 1 {
				n = "1 node"
			}
			drawCount := func() { label(n, sizeCaption, 18, 400, p.muted) }
			if toggle == nil {
				ui.Row().Style(style.Height(18), style.PaddingStart(tw(1)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).Children(drawTitle)
				drawCount()
			} else {
				chevron := iconChevronDown
				collapseTitle := "Collapse " + title
				if collapsed {
					chevron = iconChevronRight
					collapseTitle = "Expand " + title
				}
				name := ui.ButtonBase().Key("group-collapse-"+id).Label(collapseTitle).Style(style.Height(18), style.Gap(tw(1)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip), style.Cursor(style.CursorPointer))
				name.Children(func() {
					ui.Icon(chevron).Style(style.Width(12), style.Height(12)).Style(style.TextColor(p.muted), style.NoShrink(true))
					if id == favouritesGroupID {
						ui.Icon(iconStarFilled).Style(style.Width(11), style.Height(11), style.TextColor(p.favourite), style.NoShrink(true))
					}
					drawTitle()
				})
				count := ui.ButtonBase().Key("group-count-"+id).Label("Toggle "+title+" servers").Style(style.Cursor(style.CursorPointer), style.NoShrink(true))
				count.Children(drawCount)
				name.OnClick(func() {
					defer a.refreshUI()
					toggle()
				})
				count.OnClick(func() {
					defer a.refreshUI()
					toggle()
				})
			}
			iconButton("group-test-"+id, iconZap, "Test all "+title+" configs", p, iconXS, variantGhost, 10).OnClick(func() {
				defer a.refreshUI()
				var targets []server
				if id == favouritesGroupID {
					targets = a.favouriteServers()
				} else {
					for _, s := range a.subscriptions.servers {
						if s.key.sub == id || (id == customGroupID && s.key.sub == "") {
							targets = append(targets, s)
						}
					}
				}
				if len(targets) > 0 {
					a.testServers(targets...)
				}
			})
			if openDetails != nil {
				if a.subscriptionLastError(id) != "" {
					// One target for the warning and the way in: a failed
					// update is a generic warning, and the raw daemon error
					// belongs to the subscription page, not a tooltip.
					b := ui.ButtonBase().Key("group-details-"+id).Label("Last update failed. Open "+title+" subscription").Tooltip("Last update failed").Style(style.Height(tw(5)), style.Padding(0, 4), style.Gap(2), style.Radius(4), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true}), style.Hover(style.Background(p.cardHover)))
					b.Children(func() {
						ui.Icon(iconWarning).Style(style.FontSize(11), style.TextColor(p.errorC), style.NoShrink(true))
						ui.Icon(iconChevronRight).Style(style.FontSize(11), style.TextColor(p.muted), style.NoShrink(true))
					})
					b.OnClick(func() {
						defer a.refreshUI()
						openDetails()
					})
				} else {
					iconButton("group-details-"+id, iconChevronRight, "Open "+title+" subscription", p, iconXS, variantGhost, 11).OnClick(func() {
						defer a.refreshUI()
						openDetails()
					})
				}
			}
		})
	})
}

func (a *app) serverItem(p palette, s server) {
	a.serverItemAt(p, s, false)
}

func (a *app) favouriteServerItem(p palette, s server) {
	a.serverItemAt(p, s, true)
}

func (a *app) serverItemAt(p palette, s server, inFavourites bool) {
	active, ok := a.activeKey()
	a.serverListRow(p, s, "Use "+s.cfg.GetName(), ok && active == s.key, false, false, inFavourites).OnClick(func() {
		defer a.refreshUI()
		a.selectServer(s)
	})
}

// serverListRow is a server in a list, whose Menu opens the row's: with an OnPointer of its
// own, the row couldn't be dragged.
func (a *app) serverListRow(p palette, s server, action string, selected, pinned, disabled, inFavourites bool) ui.Element {
	rowID := "server:" + s.key.sub + "/" + s.key.cfg
	if inFavourites {
		rowID = "favourite:" + s.key.sub + "/" + s.key.cfg
	}
	row := ui.ButtonBase().Key(serverItemKey(serverListItem{srv: s, inFavourites: inFavourites})).Label(action).Disabled(disabled).
		Style(style.Padding(tw(1.5), tw(3), tw(1.5), tw(2)), style.Radius(tw(2)), style.MinHeight(38), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
	bg := style.Color{}
	switch {
	case selected && pinned:
		bg = p.pinnedSurface
	case selected:
		bg = p.healthySurface
	}
	a.rowSurface(row, rowID, bg, p, func() bool {
		return a.menu.open && a.menu.config != nil && a.menu.configKey == s.key
	})
	row.Children(func() {
		serverIdentity(p, s)
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			if selected && pinned {
				ui.Icon(iconCheck).Style(style.FontSize(12), style.TextColor(p.pinned), style.NoShrink(true))
			}
			a.favouriteStar(p, s, rowID)
			a.serverLatency("lat", s, p)
		})
	})
	return row
}

// serverIdentity gives server rows a common flag and title layout.
func serverIdentity(p palette, s server) {
	flag, title, detail := serverDisplay(s)
	ui.Row().Style(style.Gap(tw(2.5)), style.Align(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0), style.MarginEnd(tw(2))).Children(func() {
		iconTile(p, func() { flagElement(flag, 18) })
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ltrLabel(title, sizeBody, 16, 600, p.text)
			edited := s.cfg.GetEditedFrom() != ""
			if detail == "" && !edited {
				return
			}
			ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center), style.MinWidth(0)).Children(func() {
				if edited {
					editedBadge(p)
				}
				if detail != "" {
					ltrLabel(detail, sizeCaption, 14, 400, p.muted).Style(style.MinWidth(0))
				}
			})
		})
	})
}

// editedBadge marks the person's version of a provider's server. It is under the name, not
// beside it: a long name keeps its width, and the latency is the only badge on the right.
func editedBadge(p palette) {
	ui.Row().Style(style.Height(14), style.Padding(0, tw(1)), style.Radius(4), style.Background(p.pinnedSurface), style.NoShrink(true), style.Align(style.Center)).Children(func() {
		label("Edited", sizeMicro, 12, 600, p.pinned).Style(style.SingleLine(true))
	})
}

// serverRow shows the selected server, or guidance when none is selected.
func (a *app) serverRow(p palette) {
	ui.DynamicOn(func() string {
		a.uiStatus.Get()
		a.uiSubs.Get()
		a.uiRevision.Get()
		srv, ok := a.active()
		if !ok {
			// Only the no-selection guidance depends on reachability.
			return fmt.Sprint(a.serversUnknown(), len(a.subscriptions.servers))
		}
		return fmt.Sprint(srv.key, srv.cfg.Name, srv.cfg.EditedFrom != "", srv.subName, a.fallback(), a.status.GetActiveStale())
	}, func(string) {
		s, ok := a.active()
		row := ui.ButtonBase().Key("server-row").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(2)), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true))
		bg := style.Color{}
		a.rowSurface(row, "server-row", bg, p)
		row.Children(func() {
			var flag, title, detail string
			if ok {
				flag, title, detail = serverDisplay(s)
			} else {
				flag, title, detail = "🌐", "Select a server", ""
			}
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(tw(1))).Children(func() {
					flagElementSize(flag, 13*4.0/3, 13)
					ltrLabel(title, sizeTitle, 17, 600, p.text)
				})
				subtitle := "Choose a server to connect"
				if !ok && len(a.subscriptions.servers) == 0 {
					subtitle = "Add a config to get started"
					if a.serversUnknown() {
						subtitle = serversAwaited
					}
				}
				if ok {
					sub := s.subName
					extra := detail
					if extra == "" {
						extra = "Default server"
						if a.fallback() == pb.Fallback_FALLBACK_DIRECT {
							extra = "Proxy server"
						}
					}
					if s.cfg.GetEditedFrom() != "" {
						extra = "Edited • " + extra
					}
					subtitle = sub + " • " + extra
					if sub == "" { // the lists are still loading
						subtitle = extra
					}
					if a.status.GetActiveStale() && sub == "" {
						subtitle = "Removed • Still in use"
					}
				}
				ltrLabel(subtitle, sizeCaption, 14, 400, p.muted).Style(style.MaxWidth(180))
			})
			ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if _, listed := a.subscriptions.byKey[s.key]; ok && listed { // a removed one can't be tested
					a.favouriteStar(p, s, "server-row")
					a.serverLatency("active-latency", s, p)
				}
				ui.Box().Style(style.Width(tw(4)), style.Height(tw(4))).Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
					ui.Icon(iconChevronDown).Style(style.FontSize(15), style.TextColor(p.tertiary)).Style(style.Rotate(func() float64 {
						a.uiFrame.Get()
						a.uiRevision.Get()
						return 180 * float64(a.motion.servers.x)
					}))
				})
			})
		})
		row.OnClick(func() {
			defer a.refreshUI()
			a.toggle(sectionServers)
		})
	})
}
