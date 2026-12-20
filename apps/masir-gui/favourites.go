package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// favouritesGroupID names the pinned server group. Subscription IDs are hex, and
// "custom" names manual servers, so this never collides with either.
const favouritesGroupID = "favourites"

func favouriteID(k serverKey) string { return k.sub + "/" + k.cfg }

func parseFavouriteID(id string) (serverKey, bool) {
	sub, cfg, ok := strings.Cut(id, "/")
	if !ok || cfg == "" {
		return serverKey{}, false
	}
	return serverKey{sub: sub, cfg: cfg}, true
}

func (a *app) isFavourite(k serverKey) bool {
	return a.favourites[favouriteID(k)]
}

// favouriteVisible says whether a star shows: favourites always show, and an
// unstarred config shows its empty star only while the pointer is over its row.
func (a *app) favouriteVisible(k serverKey, rowHoverKey string) bool {
	return a.isFavourite(k) || a.hoverKey == rowHoverKey
}

// toggleFavourite changes the saved choice. The server list stays as it is until its next
// render, so unstarring inside Favourites leaves the row where it was clicked.
func (a *app) toggleFavourite(k serverKey) {
	id := favouriteID(k)
	if a.favourites == nil {
		a.favourites = map[string]bool{}
	}
	if a.favourites[id] {
		delete(a.favourites, id)
	} else {
		a.favourites[id] = true
	}
	a.favouritesChanged()
}

func (a *app) favouritesChanged() {
	a.favouritesRev++
	if a.uiFavs != nil {
		bump(a.uiFavs)
	}
	a.saveGUISettings()
	a.syncTrayMenu()
}

// favouriteServers returns starred servers in the subscriptions' order, then provider
// order, so reordering subscriptions also orders Favourites.
func (a *app) favouriteServers() []server {
	return a.favouriteServersFrom(a.subscriptions.servers)
}

func (a *app) favouriteServersFrom(servers []server) []server {
	var out []server
	for _, s := range servers {
		if a.isFavourite(s.key) {
			out = append(out, s)
		}
	}
	return out
}

// removeFavouritesForSubscription drops the saved stars of a removed subscription.
func (a *app) removeFavouritesForSubscription(subID string) {
	changed := false
	for id := range a.favourites {
		if k, ok := parseFavouriteID(id); ok && k.sub == subID {
			delete(a.favourites, id)
			changed = true
		}
	}
	if changed {
		a.favouritesChanged()
	}
}

// pruneFavourites drops stars whose subscription is gone, or whose config vanished in a
// successful provider refresh. Failed or empty refreshes keep the stars so offline
// starts do not lose them; subscription files that failed to load are named in
// incomplete and are not treated as removed.
func (a *app) pruneFavourites(subs []*pb.Subscription, incomplete map[string]bool) {
	if len(a.favourites) == 0 {
		return
	}
	byID := make(map[string]*pb.Subscription, len(subs))
	for _, s := range subs {
		byID[s.Id] = s
	}
	changed := false
	for id := range a.favourites {
		k, ok := parseFavouriteID(id)
		if !ok {
			delete(a.favourites, id)
			changed = true
			continue
		}
		sub := byID[k.sub]
		if sub == nil {
			if incomplete[k.sub] {
				continue
			}
			delete(a.favourites, id)
			changed = true
			continue
		}
		if sub.GetLastError() != "" || len(sub.GetConfigs()) == 0 {
			continue
		}
		found := false
		for _, cfg := range sub.GetConfigs() {
			if cfg.Id == k.cfg {
				found = true
				break
			}
		}
		if !found {
			delete(a.favourites, id)
			changed = true
		}
	}
	if changed {
		a.favouritesChanged()
	}
}

// favouriteStar draws the star toggle on a config row or the selected-server row. An
// unstarred star is invisible until its row is hovered; a starred one is always shown.
func (a *app) favouriteStar(p palette, s server, rowHoverKey string) ui.Element {
	_, title, _ := serverDisplay(s)
	if title == "" {
		title = s.cfg.GetName()
	}
	b := ui.ButtonBase().Key("favourite-"+rowHoverKey).
		Label(func() string {
			a.uiFavs.Get()
			if a.isFavourite(s.key) {
				return "Unfavourite " + title
			}
			return "Favourite " + title
		}).
		Tooltip(func() string {
			a.uiFavs.Get()
			if a.isFavourite(s.key) {
				return "Remove from Favourites"
			}
			return "Add to Favourites"
		}).
		Style(style.Width(tw(5.5)), style.Height(tw(5.5)), style.Radius(tw(1.5)), style.Cursor(style.CursorPointer),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Background(style.Transparent),
			style.Hover(style.Background(p.cardHover)),
			style.Opacity(func() float64 {
				a.uiHover.Get()
				a.uiFavs.Get()
				if a.favouriteVisible(s.key, rowHoverKey) {
					return 1
				}
				return 0
			}),
			style.FocusVisible(style.Opacity(1)),
			ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true, Opacity: true}))
	b.Children(func() {
		ui.DynamicOn(func() bool {
			a.uiFavs.Get()
			return a.isFavourite(s.key)
		}, func(on bool) {
			icon, color := iconStar, p.muted
			if on {
				icon, color = iconStarFilled, p.favourite
			}
			ui.Icon(icon).Style(style.FontSize(13), style.TextColor(color))
		})
	})
	b.OnClick(func() { a.toggleFavourite(s.key) })
	return b
}
