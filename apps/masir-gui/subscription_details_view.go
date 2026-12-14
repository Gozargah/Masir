package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type subscriptionDetailsKey struct {
	session   *int
	sub       *pb.Subscription
	active    serverKey
	hasActive bool
	err       string
}

func (a *app) subscriptionDetailsKey() subscriptionDetailsKey {
	active, hasActive := a.activeKey()
	return subscriptionDetailsKey{
		session:   a.subscriptionPage.session,
		sub:       a.selectedSubscription(),
		active:    active,
		hasActive: hasActive,
		err:       a.subscriptionPage.err,
	}
}

func (a *app) subscriptionDetailsView(p palette) {
	ui.DynamicOn(binding(a, a.subscriptionDetailsKey), func(subscriptionDetailsKey) {
		a.subscriptionDetailsBody(p)
	})
}
func (a *app) subscriptionDetailsBody(p palette) {
	s := a.selectedSubscription()
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Subscription", func() {
				if s != nil {
					iconButton("edit-subscription", iconPencil, "Edit subscription", p, iconSM, variantGhost, 15).OnClick(func() {
						defer a.refreshUI()
						a.openSubscriptionEdit()
					})
				}
			})
		})
		if s == nil {
			label("This subscription is no longer available.", sizeBody, 18, 400, p.muted).Style(style.Padding(0, pageInset))
			return
		}

		ui.Column().Style(style.Padding(0, pageInset), style.Gap(10), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			a.subscriptionOverview(p, s)
			// Keep the server group framed while only its rows scroll and virtualize.
			ui.Column().Label("Subscription server group").Style(style.Radius(cardRadius), style.Background(p.card), style.BorderWidth(1), style.BorderColor(p.borderDefault), style.Overflow(style.Clip), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
				configs := s.GetConfigs()
				a.groupHeader(p, s.Id, subscriptionName(s), len(configs), false, "Subscription server header", nil, nil)
				cardDivider(p)
				a.subscriptionNodes.Key = func(i int) any {
					if len(configs) == 0 {
						return "empty-" + s.Id
					}
					if i < len(configs) {
						return serverKey{s.Id, configs[i].Id}
					}
					return nil
				}
				a.subscriptionNodes.Label = func(i int) string {
					if i < len(configs) {
						return configs[i].Name
					}
					return ""
				}
				containListScroll(indexedList(&a.subscriptionNodes, max(1, len(configs)), func(i int) {
					if len(configs) == 0 {
						label("No servers yet. Refresh to try importing them again.", sizeCaption, 16, 400, p.muted).Style(style.Padding(10, 6))
						return
					}
					cfg := configs[i]
					a.serverItem(p, server{key: serverKey{s.Id, cfg.Id}, subName: s.Name, cfg: cfg})
				})).Label("Subscription servers").Style(style.Padding(4, 6, 6)).ScrollbarInsets(style.Pad(0, 1, 0)).Style(style.Gap(3), style.Grow(1), style.Basis(0), style.MinHeight(0))
			})
		})
		a.subscriptionDetailsFooter(p, s)
	})
}

func (a *app) subscriptionOverview(p palette, s *pb.Subscription) {
	c := ui.Current()
	ui.Column().Style(style.Gap(10), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Padding(0, tw(1), 0, tw(1)), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Gap(3), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				label(subscriptionName(s), sizeTitle, 18, 600, p.text).Style(style.SingleLine(true))
				ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
					ui.Icon(iconGlobe).Style(style.FontSize(11), style.TextColor(p.muted))
					label(subscriptionProvider(s), sizeCaption, 15, 400, p.muted).Style(style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
				})
			})
			ui.Column().Style(style.Align(style.End), style.Gap(3), style.NoShrink(true)).Children(func() {
				active, ok := a.activeKey()
				interval := "Automatic"
				if n := s.UpdateIntervalMinutes; n > 0 {
					interval = fmt.Sprintf("Every %d mins", n)
					if n == 1 {
						interval = "Every 1 min"
					}
				}
				if ok && active.sub == s.Id {
					a.subscriptionActiveBadge(p, s.Id)
					interval = "Refresh: " + strings.ToLower(interval)
				} else {
					label("Auto-refresh", sizeMicro, 14, 500, p.muted)
				}
				label(interval, sizeMicro, 14, 400, p.muted).Style(style.SingleLine(true))
			})
		})
		cardBox(p, func() {
			usage, fraction := subscriptionUsage(s)
			subscriptionInfoRow(p, iconDownload, "Traffic", usage)
			if s.GetUsage().GetTotalBytes() > 0 {
				ui.Column().Style(style.Padding(0, 10, 8)).Children(func() { subscriptionUsageBar(p, fraction) })
			}
			cardDivider(p)
			subscriptionInfoRow(p, iconCalendar, "Expiry", subscriptionExpiry(s, c.Now()))
		})
		message := ""
		if s.LastError != "" {
			message = failure.RefreshHint(errors.New(s.LastError), len(s.GetConfigs()) > 0)
		}
		if a.subscriptionPage.err != "" {
			message = a.subscriptionPage.err
		}
		if message != "" {
			ui.Column().Style(style.NoShrink(true), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Column().Style(style.Gap(4), style.Padding(8), style.Radius(cardRadius), style.Background(p.errorSurface), style.NoShrink(true)).Children(func() {
					ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
						ui.Icon(iconBan).Style(style.FontSize(12), style.TextColor(p.errorC), style.NoShrink(true))
						title := "Subscription needs attention"
						if a.subscriptionPage.refreshFailed || a.subscriptionPage.err == "" {
							title = "Couldn't refresh the subscription"
						}
						label(title, sizeCaption, 15, 600, p.errorC)
					})
					label(message, sizeCaption, 15, 400, p.text).Style(style.MaxLines(3)).Selectable()
				})
				label("Last attempt: "+refreshTime(s.CheckedAtMs), sizeMicro, 14, 400, p.muted)
			})
		}
	})
}

func subscriptionInfoRow(p palette, icon *ui.SVG, title, value string) {
	ui.Row().Style(style.Padding(7, 10), style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Icon(icon).Style(style.FontSize(13), style.TextColor(p.muted), style.NoShrink(true))
		ui.Column().Style(style.Gap(1), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			label(title, sizeMicro, 12, 500, p.muted)
			label(value, sizeCaption, 15, 400, p.text).Style(style.MaxLines(2))
		})
	})
}

type subscriptionDetailsFooterKey struct {
	id       string
	updated  int64
	name     string
	busy     bool
	removing bool
}

func (a *app) subscriptionDetailsFooter(p palette, s *pb.Subscription) {
	ui.DynamicOn(func() subscriptionDetailsFooterKey {
		a.uiRevision.Get()
		a.uiSubs.Get()
		st := &a.subscriptionPage
		return subscriptionDetailsFooterKey{
			id:       s.Id,
			updated:  s.UpdatedAtMs,
			name:     subscriptionName(s),
			busy:     st.busy || a.subscriptionRefreshing[s.Id],
			removing: st.removing,
		}
	}, func(k subscriptionDetailsFooterKey) {
		st := &a.subscriptionPage
		busy := k.busy
		ui.Column().Style(style.Padding(8, pageInset, pageInset)).Style(style.Gap(7), style.NoShrink(true)).Children(func() {
			cardDivider(p)
			ui.Row().Style(style.Align(style.Center), style.Gap(3)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.PaddingStart(tw(1)), style.Gap(1)).Children(func() {
					label("Last refreshed", sizeMicro, 12, 500, p.muted).Style(style.SingleLine(true))
					label(refreshTime(s.UpdatedAtMs), sizeCaption, 15, 400, p.text).Style(style.SingleLine(true))
				})
				b := ui.ButtonBase().Key("refresh-details").Label("Refresh "+subscriptionName(s)).Style(style.Height(22), style.Padding(0, 8), style.Gap(3), style.Radius(5), style.Align(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true))
				b.Style(style.Background(p.cardHover)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault))
				b.Style(style.Hover(style.Background(p.cardActive)))
				if busy {
					b.Style(style.Opacity(0.5))
				}
				b.Children(func() {
					if a.subscriptionRefreshing[s.Id] {
						ui.Spinner().Style(style.Width(11), style.Height(11))
					} else {
						ui.Icon(iconRefresh).Style(style.FontSize(11), style.TextColor(p.text))
					}
					label("Refresh", sizeMicro, 14, 500, p.text)
				})
				b.OnClick(func() {
					defer a.refreshUI()
					if !busy {
						a.refreshSubscription(s.Id)
					}
				})
				if !st.removing {
					b := ui.ButtonBase().Key("remove-subscription").Label("Remove").Style(style.Height(22), style.Padding(0, 8), style.Gap(3), style.Radius(5), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true))
					b.Style(style.Hover(style.Background(p.errorSurface)))
					if busy {
						b.Style(style.Opacity(0.5))
					}
					b.Children(func() {
						ui.Icon(iconTrash).Style(style.FontSize(11), style.TextColor(p.errorC))
						label("Remove", sizeMicro, 14, 500, p.errorC)
					})
					b.OnClick(func() {
						defer a.refreshUI()
						if !busy {
							st.removing = true
						}
					})
				}
			})
			if st.removing {
				label("Remove this subscription and its servers?", sizeCaption, 15, 500, p.errorC)
				ui.Row().Style(style.Gap(6)).Children(func() {
					removeBtn := ui.ButtonBase().Key("confirm-remove").Label("Remove").Style(style.Height(22), style.Padding(0, 8), style.Gap(3), style.Radius(5), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.Grow(1), style.Basis(0))
					bg := p.errorC
					hover := style.Hex("#961818")
					if p.dark {
						hover = style.Hex("#e0382e")
					}
					removeBtn.Style(style.Hover(style.Background(hover)))
					removeBtn.Style(style.Background(bg))
					if busy {
						removeBtn.Style(style.Opacity(0.5))
					}
					removeBtn.Children(func() {
						if st.busy {
							ui.Spinner().Style(style.Width(11), style.Height(11))
						} else {
							ui.Icon(iconTrash).Style(style.FontSize(11), style.TextColor(style.Hex("#ffffff")))
						}
						label("Remove", sizeMicro, 14, 500, style.Hex("#ffffff"))
					})
					removeBtn.OnClick(func() {
						defer a.refreshUI()
						if !busy {
							a.subscriptionAction("remove", nil)
						}
					})

					keepBtn := ui.ButtonBase().Key("cancel-remove").Label("Keep").Style(style.Height(22), style.Padding(0, 8), style.Gap(3), style.Radius(5), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.Grow(1), style.Basis(0))
					keepBtn.Style(style.Background(p.cardHover)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault))
					keepBtn.Style(style.Hover(style.Background(p.cardActive)))
					if busy {
						keepBtn.Style(style.Opacity(0.5))
					}
					keepBtn.Children(func() {
						label("Keep", sizeMicro, 14, 500, p.text)
					})
					keepBtn.OnClick(func() {
						defer a.refreshUI()
						if !busy {
							st.removing = false
						}
					})
				})
			}
		})
	})
}
