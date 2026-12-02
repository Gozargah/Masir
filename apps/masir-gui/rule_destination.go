package main

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

func (a *app) ruleDestinationAccordion(c *ui.Context, p palette, layout *ruleEditorLayout) {
	st := &a.rulePage
	open := st.expanded == "destination"
	wrap := ui.Column(c).Padding(0, 0, 8).Shrink(0)
	var settled bool
	wrap.Children(func() {
		acc := ui.AccordionBase(c)
		acc.Root.Label("Rule destination").Radius(cardRadius).Background(p.card).Border(1, p.borderDefault).Clip().Shrink(0).Children(func() {
			item := acc.Item(&open)
			row := item.Trigger.Label("Choose destination").Disabled(st.busy).Height(40).Padding(0, 10).Gap(8).AlignItems(ui.Center).Cursor(ui.CursorPointer)
			if row.Hovered() {
				row.Background(p.cardHover)
			}
			row.Children(func() {
				label(c, "Target", sizeSubhead, 16, 500, p.text).Grow(1).Basis(0).MinWidth(0)
				a.destinationBadge(c, p, st.target)
				ui.Icon(c, iconChevronRight).FontSize(12).TextColor(p.tertiary).Rotate(90 * item.Progress())
			})
			if row.Changed() && !st.busy {
				a.toggleRuleAccordion("destination")
			}
			panel := item.Panel(func() {
				panelTheme := ruleFormTheme(c, p, true)
				body := ui.Themed(c, &panelTheme).Label("Destination options").Shrink(0)
				body.Children(func() {
					index := -1
					switch {
					case st.target == "proxy" || strings.HasPrefix(st.target, "config:"):
						index = 0
					case st.target == "direct":
						index = 1
					case st.target == "block":
						index = 2
					}
					var proxySegment ui.Element
					ui.Column(c).Padding(8).Gap(6).Children(func() {
						if ruleSegmentsWith(c, "destination-kind", &index, p, func(i int, seg ui.Element) {
							if i == 0 {
								proxySegment = seg
							}
						}, "Proxy", "Direct", "Block") {
							st.target = []string{"proxy", "direct", "block"}[index]
							if index == 0 {
								st.triggerReveal()
							}
						} else if index == 0 && strings.HasPrefix(st.target, "config:") && proxySegment.Clicked() {
							st.target = "proxy"
						}
						hint := "Proxy follows your active server."
						switch {
						case st.target == "direct":
							hint = "Connect without the proxy."
						case st.target == "block":
							hint = "Reject matching connections."
						case strings.HasPrefix(st.target, "config:"):
							hint = "Pinned to the selected server."
						case strings.HasPrefix(st.target, "outbound:"):
							hint = "Uses a custom outbound."
						}
						label(c, hint, sizeMicro, 15, 400, p.muted)
					})
					if index != 0 {
						return
					}
					if len(a.subscriptions.servers) == 0 {
						label(c, "Add a subscription to pin a specific server.", sizeCaption, 16, 400, p.muted).Padding(8)
						return
					}
					panelBar(c, p, func() { searchInput(c, "destination-search", &a.ruleDestinationQuery, "Search servers…", p) }, func() {})
					a.ruleDestinationServers(c, p)
				})
			})
			settled = item.Progress() >= 1
			if layout != nil {
				layout.recordPanel(c, ruleDestinationPanelIndex, open, item, panel)
			}
		})
	})
	if st.reveal && open && layout != nil {
		layout.markReveal(ruleDestinationPanelIndex, wrap, settled)
	}
}

func (a *app) ruleDestinationServers(c *ui.Context, p palette) {
	query := strings.ToLower(strings.TrimSpace(a.ruleDestinationQuery))
	folds := &a.ruleServerFolds
	folds.update(query)
	groups := orderedGroups(a.serversMatching(query))
	var items []serverListItem
	height := float32(8)
	for i := range groups {
		g := &groups[i]
		items = append(items, serverListItem{group: g})
		height += 30
		if folds.collapsed(a, g.id) {
			continue
		}
		for _, s := range g.servers {
			items = append(items, serverListItem{srv: s})
			height += 38
		}
	}
	if len(items) == 0 {
		label(c, "No matching servers.", sizeCaption, 16, 400, p.muted).Padding(12, 8)
		return
	}
	height += float32(max(0, len(items)-1)) * 3
	if a.rulePage.destinations == nil {
		a.rulePage.destinations = new(ui.ListState)
	}
	a.rulePage.destinations.Key = func(i int) any { return serverItemKey(items[i]) }
	a.rulePage.destinations.Header = func(i int) bool { return items[i].group != nil }
	a.rulePage.destinations.Label = func(i int) string {
		if items[i].group != nil {
			return items[i].group.name
		}
		return items[i].srv.cfg.Name
	}
	containListScroll(ui.List(c, a.rulePage.destinations, len(items), func(i int) {
		it := items[i]
		if it.group != nil {
			g := it.group
			a.groupHeader(c, p, g.id, g.name, len(g.servers), folds.collapsed(a, g.id), "Target server group "+g.name, func() { folds.toggle(a, g.id) }, nil)
			return
		}
		a.ruleDestinationServer(c, p, it.srv)
	})).Label("Target servers").Height(min(maxMainListHeight, height)).Shrink(0).Padding(4, 6).Gap(3).ScrollbarInsets(0, 1, 0)
}

func (a *app) ruleDestinationServer(c *ui.Context, p palette, s server) {
	target := "config:" + s.key.sub + "/" + s.key.cfg
	pinned := a.rulePage.target == target
	action := "Pin "
	if pinned {
		action = "Unpin "
	}
	if a.serverListRow(c, p, s, action+s.subName+" "+s.cfg.Name, pinned, true, a.rulePage.busy) {
		if a.rulePage.target == target {
			a.rulePage.target = "proxy"
		} else {
			a.rulePage.target = target
		}
	}
}
