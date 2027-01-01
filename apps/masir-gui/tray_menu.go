package main

import (
	"runtime"
	"strings"

	"github.com/egoist/mygo"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// trayFavouriteLimit keeps the tray menu short: only the first starred servers
// show, with no overflow entry.
const trayFavouriteLimit = 5

// favouriteMenuSubtitle names the subscription first, then the config's own remarks
// when it has any.
func favouriteMenuSubtitle(subName, remarks string) string {
	if subName == "" {
		return remarks
	}
	if remarks == "" {
		return subName
	}
	return subName + " · " + remarks
}

// favouriteMenuIcon keeps the flag as the native menu image on every platform. On
// macOS the MyGo KeepOpen view aligns it with the first line of the two-line row.
func favouriteMenuIcon(flag string) *mygo.MenuIcon {
	return flagMenuIcon(flag)
}

func (s *shell) trayStatusMenuItem() *mygo.MenuItem {
	f := s.a.trayFooterState()
	switch runtime.GOOS {
	case "darwin":
		// The patched macOS KeepOpen view draws an empty label with a two-line,
		// tab-separated subtitle as the two-column footer; Badge carries the
		// status dot's tone.
		return &mygo.MenuItem{
			ID:       "tray-status",
			KeepOpen: true,
			Disabled: true,
			Subtitle: f.columnsSubtitle(),
			Badge:    f.tone,
		}
	case "windows":
		// Windows 11's owner-drawn menus parse the same two-line columns and
		// tone; Windows 10's native fallback reads the compact state, app and
		// version without the proxy from menuLabel.
		return &mygo.MenuItem{
			ID:       "tray-status",
			Disabled: true,
			Subtitle: f.columnsSubtitle(),
			Badge:    f.tone,
		}
	default:
		return &mygo.MenuItem{
			ID:       "tray-status",
			Label:    f.shortLine(),
			Disabled: true,
		}
	}
}

// copyProxyEnv copies the proxy env command. On macOS the KeepOpen item shows
// the confirmation in place; Windows shows a tray notification, and Linux keeps
// its notification for the copied command.
func (s *shell) copyProxyEnv() {
	s.a.copyProxyEnv()
	if trayFeedbackOS == "windows" {
		s.trayFeedback(trayProxyCopiedNotice)
	} else if trayFeedbackOS != "darwin" && s.tray != nil {
		showTrayNotification(trayProxyCopiedNotice)
	}
}

// openSettings opens the panel on its Settings page.
func (s *shell) openSettings() {
	s.show()
	s.a.openPage(settingsPath)
	s.sync()
}

// trayFavourites returns the favourites the menu shows, capped at limit.
func (s *shell) trayFavourites(limit int) []server {
	favs := s.a.favouriteServers()
	if limit > 0 && len(favs) > limit {
		favs = favs[:limit]
	}
	return favs
}

// serverMenuLabel returns the title and second line of a server menu row.
func serverMenuLabel(srv server) (title, subtitle string) {
	_, title, detail := serverDisplay(srv)
	if title == "" {
		title = srv.cfg.GetName()
	}
	subtitle = favouriteMenuSubtitle(srv.subName, detail)
	if subtitle == "" {
		subtitle = " "
	}
	return title, subtitle
}

// connectMenuItem is the single Connected/Disconnected toggle under Open Masir.
func (s *shell) connectMenuItem() *mygo.MenuItem {
	on := s.a.trayConnected()
	item := &mygo.MenuItem{
		ID:    "tray-connect",
		Label: s.a.trayConnectLabel(),
		Click: func(*mygo.MenuItem, *mygo.Window) {
			on := !s.a.trayConnected()
			s.a.setPowerThen(on, func() {
				if on {
					s.trayFeedback("Connected")
				} else {
					s.trayFeedback("Disconnected")
				}
			}, s.trayFailed)
			s.sync()
			s.refreshOpenTrayMenu()
		},
	}
	if runtime.GOOS == "darwin" {
		item.KeepOpen = true
		item.BadgeAlign = mygo.BadgeAlignRight
		if on {
			item.Badge = "✓"
		}
	} else {
		item.Type = mygo.MenuItemCheckbox
		item.Checked = on
	}
	return item
}

// activeServerMenuItem is the active server row. It stays in the menu even
// while hidden because a displayed favourite already represents the active
// server, so an open menu can show it if the daemon later selects another server.
func (s *shell) activeServerMenuItem(displayed map[serverKey]bool) *mygo.MenuItem {
	item := &mygo.MenuItem{ID: "tray-active-server", Hidden: true}
	if runtime.GOOS == "darwin" {
		item.KeepOpen = true
		item.BadgeAlign = mygo.BadgeAlignRight
		item.Badge = "✓"
		// Nonempty placeholders build the two-line view with its subtitle
		// field before an active server exists to fill it.
		item.Label, item.Subtitle = " ", " "
	} else {
		item.Type = mygo.MenuItemCheckbox
		item.Checked = true
	}
	item.Click = func(*mygo.MenuItem, *mygo.Window) {
		srv, ok := s.a.active()
		if !ok {
			return
		}
		title, _ := serverMenuLabel(srv)
		s.a.selectServerThen(srv, func() { s.trayFeedback("Selected " + title) }, s.trayFailed)
		s.sync()
		s.refreshOpenTrayMenu()
	}
	if srv, ok := s.a.active(); ok {
		flag, _, _ := serverDisplay(srv)
		title, subtitle := serverMenuLabel(srv)
		item.Label, item.Subtitle, item.Icon = title, subtitle, favouriteMenuIcon(flag)
		item.Hidden = displayed[srv.key]
	}
	return item
}

// refreshActiveServerMenuItem updates the active server row in an open menu.
func (s *shell) refreshActiveServerMenuItem(it *mygo.MenuItem, displayed map[serverKey]bool) {
	srv, ok := s.a.active()
	visible := ok && !displayed[srv.key]
	if it.IsVisible() != visible {
		it.SetVisible(visible)
	}
	if !visible {
		return
	}
	flag, _, _ := serverDisplay(srv)
	title, subtitle := serverMenuLabel(srv)
	if it.Label != title {
		it.SetLabel(title)
	}
	if it.Subtitle != subtitle {
		it.SetSubtitle(subtitle)
	}
	if icon := favouriteMenuIcon(flag); it.Icon != icon {
		it.SetIcon(icon)
	}
	if runtime.GOOS == "darwin" {
		if it.Badge != "✓" {
			it.SetBadge("✓")
		}
	} else if !it.Checked {
		it.SetChecked(true)
	}
}

// routingFallbackItems puts the fallback choices directly in the root menu, with
// a small heading and a check on the active option, in the words the panel ends its rules with.
func (s *shell) routingFallbackItems() []*mygo.MenuItem {
	tunnel := s.a.fallback() != pb.Fallback_FALLBACK_DIRECT
	header := &mygo.MenuItem{
		ID:       "tray-routing-heading",
		Disabled: true,
	}
	if runtime.GOOS == "darwin" {
		header.KeepOpen = true
		header.Subtitle = s.a.elseName()
	} else {
		header.Label = s.a.elseName()
	}
	tunnelItem := &mygo.MenuItem{
		ID:    "routing-tunnel",
		Label: elseProxy,
		Icon:  appMenuIcon("tunnel", iconShuffle),
		Click: func(*mygo.MenuItem, *mygo.Window) {
			s.a.setFallbackThen(pb.Fallback_FALLBACK_PROXY, func() {
				s.trayFeedback(s.a.elseName() + ": " + elseProxy)
			}, s.trayFailed)
			s.sync()
			s.refreshOpenTrayMenu()
		},
	}
	directItem := &mygo.MenuItem{
		ID:    "routing-direct",
		Label: elseGoesDirect,
		Icon:  appMenuIcon("direct", iconDirect),
		Click: func(*mygo.MenuItem, *mygo.Window) {
			s.a.setFallbackThen(pb.Fallback_FALLBACK_DIRECT, func() {
				s.trayFeedback(s.a.elseName() + ": " + elseGoesDirect)
			}, s.trayFailed)
			s.sync()
			s.refreshOpenTrayMenu()
		},
	}
	if runtime.GOOS == "darwin" {
		for _, it := range []*mygo.MenuItem{tunnelItem, directItem} {
			it.KeepOpen = true
			it.BadgeAlign = mygo.BadgeAlignRight
		}
		if tunnel {
			tunnelItem.Badge = "✓"
		} else {
			directItem.Badge = "✓"
		}
	} else {
		// Checkboxes, like favourites, so Windows and Linux show the same check
		// mark for the selected fallback instead of a radio bullet.
		tunnelItem.Type, tunnelItem.Checked = mygo.MenuItemCheckbox, tunnel
		directItem.Type, directItem.Checked = mygo.MenuItemCheckbox, !tunnel
	}
	return []*mygo.MenuItem{header, tunnelItem, directItem}
}

func (s *shell) favouriteMenuItems(limit int) []*mygo.MenuItem {
	// Build a row for every favourite and hide rows past limit so a removal
	// can promote the next favourite while the open menu stays usable.
	favs := s.a.favouriteServers()
	items := make([]*mygo.MenuItem, 0, len(favs)+1)
	if len(favs) > 0 {
		header := &mygo.MenuItem{
			ID:       "tray-favourites",
			Disabled: true,
		}
		if runtime.GOOS == "darwin" {
			// The patched KeepOpen view draws an empty label with a single-line
			// subtitle as the small muted section heading, starting at the left
			// edge where an icon would sit.
			header.KeepOpen = true
			header.Subtitle = "Favourites"
		} else {
			header.Label = "Favourites"
		}
		items = append(items, header)
	}
	selected, hasSelected := s.a.activeKey()
	for i, srv := range favs {
		srv := srv
		flag, title, detail := serverDisplay(srv)
		if title == "" {
			title = srv.cfg.GetName()
		}
		subtitle := favouriteMenuSubtitle(srv.subName, detail)
		if subtitle == "" {
			// The macOS KeepOpen view recognizes a two-line row by its subtitle.
			subtitle = " "
		}
		entry := &mygo.MenuItem{
			ID:       "favourite:" + favouriteID(srv.key),
			Label:    title,
			Subtitle: subtitle,
			Icon:     favouriteMenuIcon(flag),
			Hidden:   limit > 0 && i >= limit,
			// MyGo's patched macOS view keeps the native NSMenu open while a
			// favourite is chosen; Windows and Linux close their menu.
			KeepOpen: runtime.GOOS == "darwin",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				target := srv
				if current, ok := s.a.subscriptions.byKey[srv.key]; ok {
					target = current
				}
				title, _ := serverMenuLabel(target)
				s.a.selectServerThen(target, func() { s.trayFeedback("Selected " + title) }, s.trayFailed)
				s.sync()
				s.refreshOpenTrayMenu()
			},
		}
		if runtime.GOOS == "darwin" {
			entry.BadgeAlign = mygo.BadgeAlignRight
			if hasSelected && selected == srv.key {
				// Marks the patched KeepOpen view's native check icon.
				entry.Badge = "✓"
			}
		} else {
			entry.Type = mygo.MenuItemCheckbox
			entry.Checked = hasSelected && selected == srv.key
		}
		items = append(items, entry)
	}
	return items
}

func (s *shell) trayMenuItems() []*mygo.MenuItem {
	github := &mygo.MenuItem{
		ID:    "tray-github",
		Label: "Star Masir on GitHub",
		Icon:  appMenuIcon("github", iconGitHub),
		Click: func(*mygo.MenuItem, *mygo.Window) { s.a.starOnGitHub() },
	}
	if s.a.starHistory.Starred {
		github = &mygo.MenuItem{
			ID:    "tray-github",
			Label: "Masir on GitHub",
			Icon:  appMenuIcon("github", iconGitHub),
			Click: func(*mygo.MenuItem, *mygo.Window) { s.a.openGitHub() },
		}
	}
	items := []*mygo.MenuItem{
		{
			ID:    "tray-open",
			Label: "Open Masir",
			Icon:  appMenuIcon("open", iconApp),
			Click: func(*mygo.MenuItem, *mygo.Window) { s.show() },
		},
		s.connectMenuItem(),
	}
	displayedFavourites := make(map[serverKey]bool)
	for _, srv := range s.trayFavourites(trayFavouriteLimit) {
		displayedFavourites[srv.key] = true
	}
	items = append(items, s.activeServerMenuItem(displayedFavourites))
	if favs := s.favouriteMenuItems(trayFavouriteLimit); len(favs) > 0 {
		sep := mygo.Separator()
		sep.ID = "tray-favourites-separator"
		items = append(items, sep)
		items = append(items, favs...)
	}
	items = append(items, mygo.Separator())
	items = append(items, s.routingFallbackItems()...)
	copyLabel := "Copy Proxy Command"
	if s.a.trayNotice != "" {
		copyLabel = s.a.trayNotice
	}
	copyProxy := &mygo.MenuItem{
		ID:    "tray-copy-proxy",
		Label: copyLabel,
		Icon:  appMenuIcon("copy-proxy", iconClipboard),
		Click: func(*mygo.MenuItem, *mygo.Window) { s.copyProxyEnv() },
	}
	if runtime.GOOS == "darwin" {
		copyProxy.KeepOpen = true
	}
	items = append(items,
		mygo.Separator(),
		&mygo.MenuItem{
			ID:          "tray-settings",
			Label:       "Settings",
			Accelerator: "CmdOrCtrl+,",
			Icon:        appMenuIcon("settings", iconSettings),
			Click:       func(*mygo.MenuItem, *mygo.Window) { s.openSettings() },
		},
		copyProxy,
		&mygo.MenuItem{
			ID:    "tray-updates",
			Label: "Check for Updates",
			Icon:  appMenuIcon("updates", iconRefresh),
			Click: func(*mygo.MenuItem, *mygo.Window) { s.checkForUpdates() },
		},
		github,
		&mygo.MenuItem{
			Role: mygo.RoleQuit,
			Icon: appMenuIcon("quit", iconPower),
		},
		mygo.Separator(),
		s.trayStatusMenuItem(),
	)
	return items
}

func (s *shell) buildTrayMenu() *mygo.Menu {
	return mygo.NewMenu(s.trayMenuItems())
}

// refreshOpenTrayMenu updates the check marks and footer in the native menu already
// on screen, so selecting a favourite keeps the menu open and moves the check in place.
func (s *shell) refreshOpenTrayMenu() {
	m := s.trayMenu
	if m == nil {
		return
	}
	selected, hasSelected := s.a.activeKey()
	favs := s.trayFavourites(trayFavouriteLimit)
	if it := m.ItemByID("tray-connect"); it != nil {
		on := s.a.trayConnected()
		label := s.a.trayConnectLabel()
		if it.Label != label {
			it.SetLabel(label)
		}
		if runtime.GOOS == "darwin" {
			badge := ""
			if on {
				badge = "✓"
			}
			if it.Badge != badge {
				it.SetBadge(badge)
			}
		} else if it.Checked != on {
			it.SetChecked(on)
		}
	}
	displayedFavourites := make(map[serverKey]bool)
	for _, srv := range favs {
		displayedFavourites[srv.key] = true
	}
	visibleFavourites := len(favs) > 0
	for _, id := range []string{"tray-favourites-separator", "tray-favourites"} {
		if it := m.ItemByID(id); it != nil && it.IsVisible() != visibleFavourites {
			it.SetVisible(visibleFavourites)
		}
	}
	for _, it := range m.Items() {
		raw, ok := strings.CutPrefix(it.ID, "favourite:")
		if !ok {
			continue
		}
		key, ok := parseFavouriteID(raw)
		if !ok || !displayedFavourites[key] {
			if it.IsVisible() {
				it.SetVisible(false)
			}
		}
	}
	if it := m.ItemByID("tray-active-server"); it != nil {
		s.refreshActiveServerMenuItem(it, displayedFavourites)
	}
	for _, srv := range favs {
		it := m.ItemByID("favourite:" + favouriteID(srv.key))
		if it == nil {
			continue
		}
		flag, _, _ := serverDisplay(srv)
		title, subtitle := serverMenuLabel(srv)
		if it.Label != title {
			it.SetLabel(title)
		}
		if it.Subtitle != subtitle {
			it.SetSubtitle(subtitle)
		}
		if icon := favouriteMenuIcon(flag); it.Icon != icon {
			it.SetIcon(icon)
		}
		if !it.IsVisible() {
			it.SetVisible(true)
		}
		checked := hasSelected && selected == srv.key
		if runtime.GOOS == "darwin" {
			if checked {
				it.SetBadge("✓")
			} else {
				it.SetBadge("")
			}
		} else {
			it.SetChecked(checked)
		}
	}
	if it := m.ItemByID("tray-routing-heading"); it != nil {
		heading := s.a.elseName() // it depends on the rules
		if runtime.GOOS == "darwin" {
			if it.Subtitle != heading {
				it.SetSubtitle(heading)
			}
		} else if it.Label != heading {
			it.SetLabel(heading)
		}
	}
	tunnel := s.a.fallback() != pb.Fallback_FALLBACK_DIRECT
	for _, route := range []struct {
		id string
		on bool
	}{{"routing-tunnel", tunnel}, {"routing-direct", !tunnel}} {
		it := m.ItemByID(route.id)
		if it == nil {
			continue
		}
		if runtime.GOOS == "darwin" {
			if route.on {
				it.SetBadge("✓")
			} else {
				it.SetBadge("")
			}
		} else {
			it.SetChecked(route.on)
		}
	}
	if it := m.ItemByID("tray-copy-proxy"); it != nil {
		label := "Copy Proxy Command"
		if s.a.trayNotice != "" {
			label = s.a.trayNotice
		}
		if it.Label != label {
			it.SetLabel(label)
		}
	}
	if it := m.ItemByID("tray-status"); it != nil {
		f := s.a.trayFooterState()
		switch runtime.GOOS {
		case "darwin", "windows":
			it.SetSubtitle(f.columnsSubtitle())
			it.SetBadge(f.tone)
		default:
			it.SetLabel(f.shortLine())
		}
	}
}
