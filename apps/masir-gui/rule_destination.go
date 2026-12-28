package main

import (
	"strings"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *app) ruleDestinationAccordion(p palette, layout *ruleEditorLayout) {
	st := &a.rulePage
	open := st.expanded == "destination"
	wrap := ui.Column().Style(style.Padding(0, 0, 8)).Style(style.NoShrink(true))
	var settled bool
	wrap.Children(func() {
		acc := ui.AccordionBase()
		acc.Root.Label("Rule destination").Style(style.Radius(cardRadius)).Style(style.Background(p.card)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault)).Style(style.Overflow(style.Clip)).Style(style.Shrink(0)).Children(func() {
			item := a.ruleAccordion(acc, "destination")
			item.container = wrap
			row := item.Trigger.Label("Choose destination").Disabled(binding(a, func() bool { return st.busy })).Style(style.Height(40)).Style(style.Padding(0, 10)).Style(style.Gap(8)).Style(style.Align(style.Center)).Style(style.Cursor(style.CursorPointer))
			row.Style(style.Hover(style.Background(p.cardHover)))
			row.Children(func() {
				label("Target", sizeSubhead, 16, 500, p.text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
				ui.DynamicOn(func() string { a.uiRevision.Get(); return st.target }, func(target string) { a.destinationBadge(p, target) })
				ui.Icon(iconChevronRight).Style(style.FontSize(12), style.TextColor(p.tertiary)).Style(style.Rotate(func() float64 { return float64(90 * item.Progress()) }))
			})

			item.Panel(func() {
				panelTheme := ruleFormTheme(p, true)
				body := ui.Themed(&panelTheme).Label("Destination options").Style(style.NoShrink(true))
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
					ui.Column().Style(style.Padding(8), style.Gap(6)).Children(func() {
						ruleSegmentsWith("destination-kind", &index, p, func(i int, seg ui.Element, selected *ui.Signal[int]) {
							seg = seg.Disabled(binding(a, func() bool { return st.busy }))
							if i == 0 {
								seg.Label("Use Proxy for rule")
								proxySegment = seg
								seg.OnClick(func() {
									if st.busy {
										return
									}
									selected.Set(0)
									index = 0
									st.target = "proxy"
									st.triggerReveal()
									a.refreshUI()
								})
							}
						}, "Proxy", "Direct", "Block").OnChange(func() {
							if st.busy {
								return
							}
							st.target = []string{"proxy", "direct", "block"}[index]
							if index == 0 {
								st.triggerReveal()
							}
							a.refreshUI()
						})
						proxySegment.OnPointer(func(ev ui.PointerEvent) {
							if ev.Kind != ui.PointerRelease || st.busy {
								return
							}
							if strings.HasPrefix(st.target, "config:") {
								st.target = "proxy"
								a.refreshUI()
							}
						})

						ui.Dynamic(func() {
							a.uiRevision.Get()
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
							label(hint, sizeMicro, 15, 400, p.muted)
						})
					})
					ui.DynamicOn(binding(a, func() bool { return strings.HasPrefix(st.target, "config:") }), func(pinned bool) {
						if !pinned {
							return
						}
						block := func() bool { return st.missing == pb.MissingServer_MISSING_SERVER_BLOCK }
						ui.Row().Style(style.Padding(0, 8, 8), style.Gap(8), style.Align(style.Center)).Children(func() {
							label("Block if this server leaves the subscription", sizeCaption, 16, 400, p.text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
							nativeSwitch("block-if-missing", "Block when the server is gone", block(), switchSubdued, false, st.busy, p, func(on bool) {
								if st.busy {
									return
								}
								st.missing = pb.MissingServer_MISSING_SERVER_USE_SELECTED
								if on {
									st.missing = pb.MissingServer_MISSING_SERVER_BLOCK
								}
								a.refreshUI()
							}, binding(a, block))
						})
					})
					type servers struct{ pin, none, unknown, failed bool }
					ui.DynamicOn(binding(a, func() servers {
						a.uiSubs.Get()
						return servers{
							pin:     st.target == "proxy" || strings.HasPrefix(st.target, "config:"),
							none:    len(a.subscriptions.servers) == 0,
							unknown: a.serversUnknown(),
							failed:  a.serversState() == serversFailed,
						}
					}), func(s servers) {
						if !s.pin {
							return
						}
						if s.none {
							text := "Add a config to pin a specific server."
							switch {
							case s.failed:
								text = "Couldn't load your servers."
							case s.unknown:
								text = serversAwaited
							}
							label(text, sizeCaption, 16, 400, p.muted).Style(style.Padding(8))
							return
						}
						panelBar(p, func() { searchInput("destination-search", &a.ruleDestinationQuery, "Search servers…", p, a) }, func() {})
						a.ruleDestinationServers(p)
					})
				})
			})
			settled = item.Settled()
			if layout != nil {
				layout.recordPanel(ruleDestinationPanelIndex, item)
			}
		})
	})
	if st.reveal && open && layout != nil {
		layout.markReveal(ruleDestinationPanelIndex, wrap, settled)
	}
}

type ruleDestinationKey struct {
	query  string
	subs   uint64
	folds  uint64
	target string
}

func (a *app) ruleDestinationKey() ruleDestinationKey {
	a.uiRevision.Get()
	a.uiSubs.Get()
	folds := &a.ruleServerFolds
	query := strings.ToLower(strings.TrimSpace(a.ruleDestinationQuery))
	folds.update(query)
	foldRev := a.serverFoldRev
	if query != "" {
		foldRev = folds.rev
	}
	return ruleDestinationKey{
		query:  a.ruleDestinationQuery,
		subs:   a.subsRev,
		folds:  foldRev,
		target: a.rulePage.target,
	}
}

func (a *app) ruleDestinationServers(p palette) {
	ui.DynamicOn(a.ruleDestinationKey, func(ruleDestinationKey) {
		a.ruleDestinationRows(p)
	})
}
func (a *app) ruleDestinationRows(p palette) {
	query := strings.ToLower(strings.TrimSpace(a.ruleDestinationQuery))
	folds := &a.ruleServerFolds
	folds.update(query)
	items, height, _ := a.ruleDestModel.update(a, query, serverKey{}, false, folds)
	if len(items) == 0 {
		label("No matching servers.", sizeCaption, 16, 400, p.muted).Style(style.Padding(12, 8))
		return
	}
	if a.rulePage.destinations == nil {
		a.rulePage.destinations = new(listState)
	}
	a.rulePage.destinations.Key = func(i int) any { return serverItemKey(items[i]) }
	a.rulePage.destinations.Header = func(i int) bool { return items[i].group != nil }
	a.rulePage.destinations.Label = func(i int) string {
		if items[i].group != nil {
			return items[i].group.name
		}
		_, title, _ := serverDisplay(items[i].srv)
		return title
	}
	a.rulePage.destinations.Menu = a.serverRowMenu(serverItemMenu(items))
	containListScroll(indexedList(a.rulePage.destinations, len(items), func(i int) {
		it := items[i]
		if it.group != nil {
			g := it.group
			ui.Column().Style(style.Background(p.listHeader), style.Margin(0, -rulePickerListInset, 0, -rulePickerListInset)).Children(func() {
				// No details opener here: the picker cannot leave a rule edit
				// for the subscription, so the main server picker carries the
				// failed-refresh warning.
				a.groupHeader(p, g.id, g.name, len(g.servers), folds.collapsed(a, g.id), "Target server group "+g.name, func() { folds.toggle(a, g.id) }, nil)
			})
			return
		}
		a.ruleDestinationServer(p, it.srv, it.inFavourites)
	})).Label("Target servers").Style(style.Height(min(maxMainListHeight, height)), style.NoShrink(true), style.Padding(0, rulePickerListInset, 4, rulePickerListInset), style.Gap(3)).ScrollbarInsets(style.Pad(0, 1, 0))
}

func (a *app) ruleDestinationServer(p palette, s server, inFavourites bool) {
	target := "config:" + s.key.sub + "/" + s.key.cfg
	pinned := a.rulePage.target == target
	action := "Pin "
	if pinned {
		action = "Unpin "
	}
	row := a.serverListRow(p, s, action+s.subName+" "+s.cfg.Name, pinned, true, false, inFavourites)
	row.Disabled(binding(a, func() bool { return a.rulePage.busy }))
	row.OnClick(func() {
		if a.rulePage.busy {
			return
		}
		defer a.refreshUI()
		if a.rulePage.target == target {
			a.rulePage.target = "proxy"
		} else {
			a.rulePage.target = target
		}
	})
}
