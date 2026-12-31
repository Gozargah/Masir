package main

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// favouritesGroupID names the pinned server group, and customGroupID that of servers in no
// subscription. Subscription IDs are hex, so neither collides with one.
const (
	favouritesGroupID = "favourites"
	customGroupID     = "custom"
)

func favouriteID(k serverKey) string { return k.sub + "/" + k.cfg }

func parseFavouriteID(id string) (serverKey, bool) {
	sub, cfg, ok := strings.Cut(id, "/")
	if !ok || cfg == "" {
		return serverKey{}, false
	}
	return serverKey{sub: sub, cfg: cfg}, true
}

// favouriteMeta remembers the remark and duplicate-remark occurrence of a starred
// config, so the star can follow it when a daemon reports a new config ID while the
// GUI has no pre-refresh server snapshot (for example after an offline update).
type favouriteMeta struct {
	Name      string `json:"name,omitempty"`
	NameCount int    `json:"name_count,omitempty"`
	NameIndex int    `json:"name_index,omitempty"`
}

func favouriteMetaIn(configs []*pb.SubscriptionConfig, cfgID string) (favouriteMeta, bool) {
	var name string
	for _, cfg := range configs {
		if cfg.GetId() == cfgID {
			name = cfg.GetName()
			break
		}
	}
	if name == "" {
		return favouriteMeta{}, false
	}
	meta := favouriteMeta{Name: name}
	for _, cfg := range configs {
		if cfg.GetName() != name {
			continue
		}
		if cfg.GetId() == cfgID {
			meta.NameIndex = meta.NameCount
		}
		meta.NameCount++
	}
	return meta, true
}

func favouriteReplacementFromMeta(meta favouriteMeta, configs []*pb.SubscriptionConfig) string {
	if meta.Name == "" || meta.NameCount <= 0 {
		return ""
	}
	var matches []*pb.SubscriptionConfig
	for _, cfg := range configs {
		if cfg.GetName() == meta.Name {
			matches = append(matches, cfg)
		}
	}
	// A changed duplicate-remark count cannot identify which occurrence survived.
	if len(matches) != meta.NameCount || meta.NameIndex < 0 || meta.NameIndex >= len(matches) {
		return ""
	}
	return matches[meta.NameIndex].GetId()
}

func (a *app) favouriteMetaFor(k serverKey) (favouriteMeta, bool) {
	var configs []*pb.SubscriptionConfig
	for _, srv := range a.subscriptions.servers {
		if srv.key.sub == k.sub && srv.cfg != nil {
			configs = append(configs, srv.cfg)
		}
	}
	return favouriteMetaIn(configs, k.cfg)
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
		delete(a.favouriteMeta, id)
	} else {
		a.favourites[id] = true
		if meta, ok := a.favouriteMetaFor(k); ok {
			if a.favouriteMeta == nil {
				a.favouriteMeta = map[string]favouriteMeta{}
			}
			a.favouriteMeta[id] = meta
		}
		// Last in an order of the person's own. One unstarred by mistake still has its place.
		if len(a.favouriteOrder) > 0 && !slices.Contains(a.favouriteOrder, id) {
			a.favouriteOrder = append(a.favouriteOrder, id)
		}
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

// favouriteServers returns starred servers in the order the person gave them. Until they
// move one, that is the subscriptions' order, then the servers' in each.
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
	if len(a.favouriteOrder) == 0 {
		return out
	}
	return arrange(out, a.favouriteOrder, func(s server) string { return favouriteID(s.key) })
}

// moveFavourite is dragOrder for Favourites, which show listed. Their order is kept here,
// with the stars, as the daemon knows neither.
func (a *app) moveFavourite(listed []server, row, to int) {
	order, ids := slices.Clone(a.favouriteOrder), make([]string, len(listed))
	for i, s := range listed {
		ids[i] = favouriteID(s.key)
		if !slices.Contains(order, ids[i]) {
			order = append(order, ids[i])
		}
	}
	m, ok := dragMove(ids, []int{row}, to)
	if !ok {
		return
	}
	a.favouriteOrder = m.apply(order)
	a.serverRowsRev++ // the list shows it now, unlike a star
	bump(a.uiSubs)
	a.favouritesChanged()
}

// removeFavouritesForSubscription drops the saved stars of a removed subscription.
func (a *app) removeFavouritesForSubscription(subID string) {
	changed := false
	for id := range a.favourites {
		if k, ok := parseFavouriteID(id); ok && k.sub == subID {
			delete(a.favourites, id)
			delete(a.favouriteMeta, id)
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
	oldByContent := map[string][]int{}
	for j, c := range old {
		if c.GetOutboundJson() == "" {
			continue
		}
		oldByContent[c.GetOutboundJson()] = append(oldByContent[c.GetOutboundJson()], j)
	}
	nextByContent := map[string][]int{}
	for i, c := range next {
		if c.GetOutboundJson() == "" {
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
	oldByName := map[string][]int{}
	for j, c := range old {
		if usedOld[j] {
			continue
		}
		if name := c.GetName(); name != "" {
			oldByName[name] = append(oldByName[name], j)
		}
	}
	nextByName := map[string][]int{}
	for i, c := range next {
		if owner[i] >= 0 {
			continue
		}
		if name := c.GetName(); name != "" {
			nextByName[name] = append(nextByName[name], i)
		}
	}
	for name, oi := range oldByName {
		ni := nextByName[name]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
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
		if len(oi) != len(ni) {
			continue
		}
		for k := range oi {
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

// reconcileFavourites follows a missing favourite ID to the config's updated ID and
// drops stars whose subscription is gone, or whose config vanished in a successful
// listed refresh. Failed or empty refreshes keep the stars so offline starts do not
// lose them; subscription files that failed to load are named in incomplete and are
// not treated as removed. reportsFailed distinguishes a missing subscription from an
// older daemon that omits unreadable files without naming them.
func (a *app) reconcileFavourites(subs []*pb.Subscription, incomplete map[string]bool, reportsFailed bool) {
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
	remap := func(oldID string, k serverKey, sub *pb.Subscription, nextID string) {
		delete(a.favourites, oldID)
		delete(a.favouriteMeta, oldID)
		newKey := serverKey{sub: k.sub, cfg: nextID}
		newID := favouriteID(newKey)
		a.favourites[newID] = true
		if i := slices.Index(a.favouriteOrder, oldID); i >= 0 && !slices.Contains(a.favouriteOrder, newID) {
			a.favouriteOrder[i] = newID
		}
		if meta, ok := favouriteMetaIn(sub.GetConfigs(), nextID); ok {
			if a.favouriteMeta == nil {
				a.favouriteMeta = map[string]favouriteMeta{}
			}
			a.favouriteMeta[newID] = meta
		}
		changed = true
	}
	for id := range a.favourites {
		k, ok := parseFavouriteID(id)
		if !ok {
			delete(a.favourites, id)
			delete(a.favouriteMeta, id)
			changed = true
			continue
		}
		sub := byID[k.sub]
		if sub == nil {
			if !reportsFailed || incomplete[k.sub] {
				continue
			}
			delete(a.favourites, id)
			delete(a.favouriteMeta, id)
			changed = true
			continue
		}
		if sub.GetLastError() != "" || len(sub.GetConfigs()) == 0 {
			continue
		}
		ids := resolve(k.sub, sub)
		if ids[k.cfg] {
			// Refresh the remembered remark/occurrence after renames or reordering.
			if meta, ok := favouriteMetaIn(sub.GetConfigs(), k.cfg); ok && a.favouriteMeta[id] != meta {
				if a.favouriteMeta == nil {
					a.favouriteMeta = map[string]favouriteMeta{}
				}
				a.favouriteMeta[id] = meta
				changed = true
			}
			continue
		}
		nextID := replacements[k.sub][k.cfg]
		if nextID == "" {
			nextID = favouriteReplacementFromMeta(a.favouriteMeta[id], sub.GetConfigs())
		}
		if nextID != "" && nextID != k.cfg && ids[nextID] {
			remap(id, k, sub, nextID)
			continue
		}
		delete(a.favourites, id)
		delete(a.favouriteMeta, id)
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
