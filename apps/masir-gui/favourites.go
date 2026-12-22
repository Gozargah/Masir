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

// endpointKey is the visible connection target of a config, excluding rotatable
// credentials and balanced-profile members.
type uiEndpointKey struct {
	protocol, address, network, security string
	port                                 uint32
}

func uiEndpoint(c *pb.SubscriptionConfig) (uiEndpointKey, bool) {
	if c.GetAddress() == "" {
		return uiEndpointKey{}, false
	}
	network := strings.ToLower(c.GetNetwork())
	switch network {
	case "", "raw", "tcp":
		network = "tcp"
	case "ws", "websocket":
		network = "ws"
	}
	return uiEndpointKey{
		protocol: strings.ToLower(c.GetProtocol()),
		address:  c.GetAddress(),
		port:     c.GetPort(),
		network:  network,
		security: strings.ToLower(c.GetSecurity()),
	}, true
}

// favouriteReplacements maps an old config ID to the new ID of the same logical
// entry after an update. This lets favourites follow a config even when a daemon
// stays with content-hash IDs across settings rotations.
func favouriteReplacements(old, next []*pb.SubscriptionConfig) map[string]string {
	if len(old) == 0 || len(next) == 0 {
		return nil
	}
	usedOld := make([]bool, len(old))
	owner := make([]int, len(next))
	for i := range owner {
		owner[i] = -1
	}
	assign := func(oi, ni int) {
		owner[ni] = oi
		usedOld[oi] = true
	}
	oldByName := map[string][]int{}
	for j, c := range old {
		if name := c.GetName(); name != "" {
			oldByName[name] = append(oldByName[name], j)
		}
	}
	nextByName := map[string][]int{}
	for i, c := range next {
		if name := c.GetName(); name != "" {
			nextByName[name] = append(nextByName[name], i)
		}
	}
	for i, c := range next {
		name := c.GetName()
		if name == "" || owner[i] >= 0 {
			continue
		}
		oi, ni := oldByName[name], nextByName[name]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] {
			assign(oi[0], i)
		}
	}
	oldByEndpoint := map[uiEndpointKey][]int{}
	for j, c := range old {
		if usedOld[j] {
			continue
		}
		if k, ok := uiEndpoint(c); ok {
			oldByEndpoint[k] = append(oldByEndpoint[k], j)
		}
	}
	nextByEndpoint := map[uiEndpointKey][]int{}
	for i, c := range next {
		if owner[i] >= 0 {
			continue
		}
		if k, ok := uiEndpoint(c); ok {
			nextByEndpoint[k] = append(nextByEndpoint[k], i)
		}
	}
	for k, oi := range oldByEndpoint {
		ni := nextByEndpoint[k]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
		}
	}
	oldByContent := map[string][]int{}
	for j, c := range old {
		if usedOld[j] || c.GetOutboundJson() == "" {
			continue
		}
		oldByContent[c.GetOutboundJson()] = append(oldByContent[c.GetOutboundJson()], j)
	}
	nextByContent := map[string][]int{}
	for i, c := range next {
		if owner[i] >= 0 || c.GetOutboundJson() == "" {
			continue
		}
		nextByContent[c.GetOutboundJson()] = append(nextByContent[c.GetOutboundJson()], i)
	}
	for id, oi := range oldByContent {
		ni := nextByContent[id]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
		}
	}
	oldRemaining := map[string][]int{}
	for j, c := range old {
		if !usedOld[j] && c.GetName() != "" {
			oldRemaining[c.GetName()] = append(oldRemaining[c.GetName()], j)
		}
	}
	nextRemaining := map[string][]int{}
	for i, c := range next {
		if owner[i] < 0 && c.GetName() != "" {
			nextRemaining[c.GetName()] = append(nextRemaining[c.GetName()], i)
		}
	}
	for name, oi := range oldRemaining {
		ni := nextRemaining[name]
		for k := 0; k < min(len(oi), len(ni)); k++ {
			assign(oi[k], ni[k])
		}
	}
	out := map[string]string{}
	for i, oi := range owner {
		if oi < 0 {
			continue
		}
		if oldID, newID := old[oi].GetId(), next[i].GetId(); oldID != "" && newID != "" && oldID != newID {
			out[oldID] = newID
		}
	}
	return out
}

// pruneFavourites drops stars whose subscription is gone, or whose config vanished in a
// successful provider refresh. Before dropping a missing ID it follows the same remark
// to the config's updated ID, so an update that rotates settings keeps the star. Failed
// or empty refreshes keep the stars so offline starts do not lose them; subscription
// files that failed to load are named in incomplete and are not treated as removed.
func (a *app) pruneFavourites(subs []*pb.Subscription, incomplete map[string]bool) {
	if len(a.favourites) == 0 {
		return
	}
	byID := make(map[string]*pb.Subscription, len(subs))
	for _, s := range subs {
		byID[s.Id] = s
	}
	oldBySub := map[string][]*pb.SubscriptionConfig{}
	for _, srv := range a.subscriptions.servers {
		if srv.key.sub != "" && srv.cfg != nil {
			oldBySub[srv.key.sub] = append(oldBySub[srv.key.sub], srv.cfg)
		}
	}
	newIDs := map[string]map[string]bool{}
	replacements := map[string]map[string]string{}
	resolve := func(subID string, sub *pb.Subscription) map[string]bool {
		if ids, ok := newIDs[subID]; ok {
			return ids
		}
		ids := make(map[string]bool, len(sub.GetConfigs()))
		for _, cfg := range sub.GetConfigs() {
			ids[cfg.GetId()] = true
		}
		newIDs[subID] = ids
		replacements[subID] = favouriteReplacements(oldBySub[subID], sub.GetConfigs())
		return ids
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
		ids := resolve(k.sub, sub)
		if ids[k.cfg] {
			continue
		}
		if nextID := replacements[k.sub][k.cfg]; nextID != "" && ids[nextID] {
			delete(a.favourites, id)
			a.favourites[favouriteID(serverKey{sub: k.sub, cfg: nextID})] = true
			changed = true
			continue
		}
		delete(a.favourites, id)
		changed = true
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
