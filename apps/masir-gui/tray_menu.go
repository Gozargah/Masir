package main

import (
	"runtime"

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
	if runtime.GOOS == "darwin" {
		// The patched macOS KeepOpen view draws an empty label with a two-line,
		// tab-separated subtitle as the two-column footer; Badge carries the
		// status dot's tone.
		return &mygo.MenuItem{
			ID:       "tray-status",
			KeepOpen: true,
			Disabled: true,
			Subtitle: f.macSubtitle(),
			Badge:    f.tone,
		}
	}
	return &mygo.MenuItem{
		ID:       "tray-status",
		Label:    f.line(),
		Disabled: true,
	}
}

// routingFallbackItems puts the fallback choices directly in the root menu, with
// a small heading and a check on the active option, so switching them follows the
// same keep-open path as selecting a favourite server.
func (s *shell) routingFallbackItems() []*mygo.MenuItem {
	tunnel := s.a.fallback() != pb.Fallback_FALLBACK_DIRECT
	header := &mygo.MenuItem{
		ID:       "tray-routing-heading",
		Disabled: true,
	}
	if runtime.GOOS == "darwin" {
		header.KeepOpen = true
		header.Subtitle = "Routing Fallback"
	} else {
		header.Label = "Routing Fallback"
	}
	tunnelItem := &mygo.MenuItem{
		ID:    "routing-tunnel",
		Label: "Tunnel",
		Icon:  appMenuIcon("tunnel", iconShuffle),
		Click: func(*mygo.MenuItem, *mygo.Window) {
			s.a.setFallback(pb.Fallback_FALLBACK_PROXY)
			s.sync()
			s.refreshOpenTrayMenu()
		},
	}
	directItem := &mygo.MenuItem{
		ID:    "routing-direct",
		Label: "Direct",
		Icon:  appMenuIcon("direct", iconDirect),
		Click: func(*mygo.MenuItem, *mygo.Window) {
			s.a.setFallback(pb.Fallback_FALLBACK_DIRECT)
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
		tunnelItem.Type, tunnelItem.Checked = mygo.MenuItemRadio, tunnel
		directItem.Type, directItem.Checked = mygo.MenuItemRadio, !tunnel
	}
	return []*mygo.MenuItem{header, tunnelItem, directItem}
}

func (s *shell) favouriteMenuItems(limit int) []*mygo.MenuItem {
	favs := s.a.favouriteServers()
	if limit > 0 && len(favs) > limit {
		favs = favs[:limit]
	}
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
	for _, srv := range favs {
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
			// MyGo's patched macOS view keeps the native NSMenu open while a
			// favourite is chosen and draws the native check icon in place.
			// Native Win32 and DBus menus always close on selection and use a
			// native checkbox mark, so there the menu closes as the platform does.
			KeepOpen: runtime.GOOS == "darwin",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.a.selectServer(srv)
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
	}
	if favs := s.favouriteMenuItems(trayFavouriteLimit); len(favs) > 0 {
		items = append(items, mygo.Separator())
		items = append(items, favs...)
	}
	items = append(items, mygo.Separator())
	items = append(items, s.routingFallbackItems()...)
	items = append(items,
		mygo.Separator(),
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
	favs := s.a.favouriteServers()
	if len(favs) > trayFavouriteLimit {
		favs = favs[:trayFavouriteLimit]
	}
	for _, srv := range favs {
		it := m.ItemByID("favourite:" + favouriteID(srv.key))
		if it == nil {
			continue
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
	if it := m.ItemByID("tray-status"); it != nil {
		f := s.a.trayFooterState()
		if runtime.GOOS == "darwin" {
			it.SetSubtitle(f.macSubtitle())
			it.SetBadge(f.tone)
		} else {
			it.SetLabel(f.line())
		}
	}
}
