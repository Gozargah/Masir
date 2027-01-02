package main

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type subscriptionPageState struct {
	session                 *int
	id, name, url, interval string
	removing, busy          bool
	call                    *fetchCall // the save under way
	editHeight              float32
	err                     string
	refreshFailed           bool
	refreshCheckedAt        int64
}

func (a *app) openSubscription(id string) {
	a.subscriptionPage = subscriptionPageState{id: id, session: new(int)}
	a.subscriptionNodes = listState{}

	a.openPage(subscriptionDetailsPath)
}

func (a *app) selectedSubscription() *pb.Subscription {
	return a.subscriptionByID(a.subscriptionPage.id)
}

func (a *app) subscriptionByID(id string) *pb.Subscription {
	for _, s := range a.subscriptions.subscriptions {
		if s.Id == id {
			return s
		}
	}
	return nil
}

func subscriptionProvider(s *pb.Subscription) string {
	raw := strings.TrimSpace(s.GetUrl())
	if _, rest, ok := strings.Cut(raw, "://"); ok {
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			rest = rest[:end]
		}
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			rest = rest[at+1:]
		}
		if strings.HasPrefix(rest, "[") {
			if closeIdx := strings.IndexByte(rest, ']'); closeIdx > 1 {
				return rest[1:closeIdx]
			}
		} else if host, _, hasPort := strings.Cut(rest, ":"); hasPort {
			rest = host
		}
		if rest != "" {
			return rest
		}
	}
	return "Provider not specified"
}

func subscriptionUsage(s *pb.Subscription) (string, float32) {
	u := s.GetUsage()
	if u == nil {
		return "Usage not reported", 0
	}
	used := float64(u.GetUploadBytes()) + float64(u.GetDownloadBytes())
	if u.TotalBytes <= 0 {
		return fmt.Sprintf("%.1f GB used · Unlimited", used/1e9), 0
	}
	return fmt.Sprintf("%.1f / %.1f GB", used/1e9, float64(u.TotalBytes)/1e9), float32(min(1, max(0, used/float64(u.TotalBytes))))
}

func subscriptionExpiry(s *pb.Subscription, now time.Time) string {
	ms := s.GetUsage().GetExpireAtMs()
	if ms == 0 {
		return "No expiry reported"
	}
	if ms <= now.UnixMilli() {
		return "Expired · " + time.UnixMilli(ms).Format("Jan 2, 2006")
	}
	return "Expires " + time.UnixMilli(ms).Format("Jan 2, 2006")
}

func refreshTime(ms int64) string {
	if ms == 0 {
		return "Never"
	}
	return time.UnixMilli(ms).Local().Format("Jan 2, 15:04")
}

type subscriptionsKey struct {
	subs       uint64
	active     serverKey
	hasActive  bool
	refreshing string
	movable    bool
}

func (a *app) subscriptionsKey() subscriptionsKey {
	a.uiRevision.Get()
	a.uiSubs.Get()
	a.uiStatus.Get()
	active, hasActive := a.activeKey()
	ids := make([]string, 0, len(a.subscriptionRefreshing))
	for id, on := range a.subscriptionRefreshing {
		if on {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return subscriptionsKey{
		subs:       a.subsRev,
		active:     active,
		hasActive:  hasActive,
		refreshing: strings.Join(ids, ","),
		movable:    a.movableSubs,
	}
}

func (a *app) subscriptionsView(p palette) {
	ui.DynamicOn(a.subscriptionsKey, func(subscriptionsKey) {
		a.subscriptionsBody(p)
	})
}
func (a *app) subscriptionsBody(p palette) {
	subs := providerSubscriptions(a.subscriptions.subscriptions)
	listed := subs
	if a.movableSubs {
		// With My Servers, so that what a move goes next to is what the list shows.
		listed = a.subscriptions.subscriptions
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			add := func() {
				iconButton("subscriptions-add", iconPlus, "Add Config", p, iconSM, variantGhost, 18).OnClick(func() {
					defer a.refreshUI()
					a.openPage(addSubscriptionPath)
				})
			}
			if len(subs) == 0 {
				a.pageHeader(p, "Subscriptions", add)
				return
			}
			a.pageHeader(p, "Subscriptions", func() {
				iconButton("subscriptions-refresh-all", iconRefresh, "Refresh all subscriptions", p, iconSM, variantGhost, 16).OnClick(func() {
					defer a.refreshUI()
					ids := make([]string, len(subs))
					for i, sub := range subs {
						ids[i] = sub.Id
					}
					a.refreshSubscriptions(ids...)
				})
			}, add)
		})
		if len(listed) == 0 {
			label("No subscriptions yet. Add a subscription to import servers.", sizeBody, 18, 400, p.muted).Style(style.Padding(0, pageInset, pageInset))
			return
		}
		a.subscriptionList.Key = func(i int) any {
			if i < 0 || i >= len(listed) {
				return nil
			}
			return listed[i].Id
		}
		a.reorderSubscriptions(p, listed)
		containListScroll(indexedList(&a.subscriptionList, len(listed), func(i int) {
			if listed[i].Local {
				a.localSubscriptionCard(p, listed[i])
				return
			}
			a.subscriptionCard(p, listed[i])
		})).Label("Subscription list").Style(style.Padding(0, pageInset, pageInset)).ScrollbarInsets(style.Pad(0, 2, 0)).Style(style.Gap(8), style.Grow(1), style.Basis(0), style.MinHeight(0))
	})
}

func (a *app) saveSubscription() {
	defer a.refreshUI()
	st := &a.subscriptionPage
	interval, err := strconv.ParseUint(strings.TrimSpace(st.interval), 10, 32)
	if err != nil {
		st.err = "Enter an interval in whole minutes, or 0 for automatic."
		return
	}
	u, err := url.Parse(strings.TrimSpace(st.url))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		st.err = "Enter an HTTP or HTTPS subscription URL."
		return
	}
	name, address, minutes := strings.TrimSpace(st.name), strings.TrimSpace(st.url), uint32(interval)
	a.subscriptionAction("edit", &pb.AlterSubscriptionRequest{Id: st.id, Name: &name, Url: &address, CustomUpdateIntervalMinutes: &minutes})
}

func (a *app) subscriptionAction(action string, req *pb.AlterSubscriptionRequest) {
	if action == "refresh" {
		a.refreshSubscription(a.subscriptionPage.id)
		return
	}
	st := &a.subscriptionPage
	// The order is beside the servers, so a refresh, which can take a while, doesn't hold a
	// reset up.
	if st.busy || (a.subscriptionRefreshing[st.id] && action != "reset-order") {
		return
	}
	id, session, nav := st.id, st.session, a.navRev
	st.busy, st.err, st.refreshFailed = true, "", false
	var call *fetchCall
	if action == "edit" {
		call = newFetchCall(limits.Action)
		st.call = call
	}
	if action == "remove" {
		a.subscriptionOrder.removing(id)
	}
	send := func() {
		ctx, cancel := rpc()
		defer cancel()
		var err error
		switch action {
		case "edit":
			_, err = a.d.AlterSubscription(call.ctx, req)
		case "remove":
			_, err = a.d.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: id})
		case "reset-order":
			_, err = a.d.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: id})
		}
		a.postUI(func() {
			if action == "remove" {
				a.removalAnswered(&a.subscriptionOrder, id, err == nil)
			}
			if action == "reset-order" {
				a.sendMove(a.serverOrder(id))
			}
			// Refresh even on failure: a failed fetch changes checked_at and last_error.
			a.refreshLists()
			if call != nil {
				cancelled := call.cancelled()
				call.cancel()
				if cancelled {
					return // the page is the person's again
				}
			}
			same := a.subscriptionPage.id == id && a.subscriptionPage.session == session
			if same {
				a.subscriptionPage.busy, a.subscriptionPage.call = false, nil
			}
			if !same || a.navRev != nav {
				if err != nil {
					title, act := "Couldn't save the subscription", "Save subscription"
					switch action {
					case "remove":
						title, act = "Couldn't remove the subscription", "Remove subscription"
					case "reset-order":
						title, act = "Couldn't reset the order", "Reset server order"
					}
					a.actionError(title, reportError(act, err, "try again in a moment"))
				}
				return
			}
			if err != nil {
				switch action {
				case "remove":
					a.subscriptionPage.err = reportError("Remove subscription", err, "couldn't remove the subscription. Try again")
				case "reset-order":
					a.subscriptionPage.err = reportError("Reset server order", err, "couldn't reset the order. Try again")
				default:
					a.subscriptionPage.err = reportError("Save subscription", err, "check the subscription details and try again")
				}
				return
			}
			if action == "edit" && a.path == editSubscriptionPath {
				a.goBack()
			} else if action == "reset-order" {
				a.notifyBriefly("Order reset") // the rows that moved may be out of sight
			} else if action == "remove" {
				a.removeFavouritesForSubscription(id)
				for a.path != mainPath && a.router.CanGoBack() {
					a.goBack()
				}
				if a.scrollToSubID == id {
					a.scrollToSubID = ""
				}
				if a.collapsedSubs != nil {
					delete(a.collapsedSubs, id)
				}
			}
		})
	}
	if action == "reset-order" {
		a.resetOrder(a.serverOrder(id), send)
		return
	}
	a.async(send)
}

// The card opens Details; its refresh action stays on the list.
func (a *app) subscriptionCard(p palette, s *pb.Subscription) {
	c := ui.Current()
	cardBox(p, func() {
		handled := false
		b := ui.ButtonBase().Key(s.Id).Label("Open "+subscriptionName(s)).Style(style.Width(style.Fill), style.MinWidth(0), style.Cursor(style.CursorPointer)).Style(style.Padding(8, 10, 6))
		b.Style(style.Hover(style.Background(p.cardHover)))
		b.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tw(2))).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tw(1))).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
							label(subscriptionName(s), sizeBody, 18, 600, p.text).Style(style.SingleLine(true), style.MinWidth(0), style.Shrink(1))
							a.subscriptionActiveBadge(p, s.Id)
						})
						ui.Icon(iconChevronRight).Style(style.FontSize(13), style.TextColor(p.tertiary))
					})

					ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(8)).Children(func() {
						label(subscriptionProvider(s), sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true))
						label(nodeCount(s.ConfigCount), sizeCaption, 14, 400, p.muted)
					})
				})

				u := s.GetUsage()
				if u == nil {
					label("Usage not shared by provider", sizeCaption, 15, 400, p.tertiary)
				} else {
					used := max(0, float64(u.UploadBytes)+float64(u.DownloadBytes))
					ui.Column().Style(style.Gap(5)).Children(func() {
						ui.Row().Style(style.Justify(style.SpaceBetween), style.Gap(8)).Children(func() {
							label(subscriptionBytes(used)+" used", sizeCaption, 15, 500, p.text).Style(style.SingleLine(true))
							remaining := "Unlimited"
							color := p.muted
							if u.TotalBytes > 0 {
								remaining = subscriptionBytes(max(0, float64(u.TotalBytes)-used)) + " left"
								if used >= float64(u.TotalBytes) {
									color = p.errorC
								}
							}
							label(remaining, sizeCaption, 15, 400, color).Style(style.SingleLine(true), style.NoShrink(true))
						})
						if u.TotalBytes > 0 {
							subscriptionUsageBar(p, float32(min(1, used/float64(u.TotalBytes))))
						}
					})
				}
				now := c.Now()
				if ms := u.GetExpireAtMs(); ms > 0 {
					color := p.muted
					if ms <= now.UnixMilli() {
						color = p.errorC
					} else if time.UnixMilli(ms).Sub(now) < 7*24*time.Hour {
						color = p.degraded
					}
					label(subscriptionCardExpiry(s, now), sizeCaption, 15, 400, color)
				}
				ui.Column().Style(style.Gap(4)).Children(func() {
					ui.Box().Style(style.Height(0.5), style.Background(p.borderSubtle))
					ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(6)).Children(func() {
						label(subscriptionUpdated(s.UpdatedAtMs, now), sizeMicro, 14, 400, p.tertiary).Style(style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
						if a.subscriptionRefreshing[s.Id] {
							a.cancelRefreshButton(p, s, 16)
						} else {
							label(subscriptionRefreshInterval(s), sizeMicro, 14, 400, p.tertiary).Style(style.SingleLine(true), style.NoShrink(true))
						}
						a.subscriptionRefreshButton(p, s)
					})
				})
				if n := s.GetSkippedCount(); n > 0 && s.LastError == "" {
					text := "1 server couldn't be imported"
					if n > 1 {
						text = fmt.Sprintf("%d servers couldn't be imported", n)
					}
					label(text, sizeCaption, 15, 400, p.degraded)
				}
				if s.LastError != "" && !a.subscriptionRefreshing[s.Id] { // a new refresh tells anew
					ui.Row().Style(style.Padding(5, 7), style.Radius(5), style.Background(p.errorSurface)).Children(func() {
						message := "Refresh failed · Existing nodes kept"
						if s.ConfigCount == 0 {
							message = "Refresh failed · No servers available"
						}
						label(message, sizeCaption, 15, 500, p.errorC)
					})
				}
			})
		})
		b.OnClick(func() {
			defer a.refreshUI()
			if !handled {
				a.openSubscription(s.Id)
			}
		})
	})
}

func subscriptionName(s *pb.Subscription) string {
	if strings.TrimSpace(s.Name) != "" {
		return s.Name
	}
	return subscriptionProvider(s)
}

func subscriptionBytes(n float64) string {
	switch {
	case n >= 1e12:
		return fmt.Sprintf("%.1f TB", n/1e12)
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", n/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0f MB", n/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0f KB", n/1e3)
	default:
		return fmt.Sprintf("%.0f B", n)
	}
}

func subscriptionUsageBar(p palette, fraction float32) {
	color := p.accent
	if fraction >= 1 {
		color = p.errorC
	} else if fraction >= 0.9 {
		color = p.degraded
	}
	ui.Row().Style(style.Height(4), style.Radius(2), style.Background(p.subdued), style.Overflow(style.Clip)).Children(func() {
		if fraction > 0 {
			ui.Box().Style(style.Height(4), style.Grow(fraction), style.Basis(0), style.Background(color))
		}
		if fraction < 1 {
			ui.Box().Style(style.Height(4), style.Grow(1-fraction), style.Basis(0))
		}
	})
}

func subscriptionUpdated(ms int64, now time.Time) string {
	if ms == 0 {
		return "Not refreshed yet"
	}
	elapsed := now.Sub(time.UnixMilli(ms))
	switch {
	case elapsed < time.Minute:
		return "Updated just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("Updated %dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("Updated %dh ago", int(elapsed.Hours()))
	default:
		return "Updated " + time.UnixMilli(ms).Local().Format("Jan 2")
	}
}

func subscriptionRefreshInterval(s *pb.Subscription) string {
	n := s.UpdateIntervalMinutes
	if n == 0 {
		return "Automatic"
	}
	if n%1440 == 0 {
		return fmt.Sprintf("Every %dd", n/1440)
	}
	if n%60 == 0 {
		return fmt.Sprintf("Every %dh", n/60)
	}
	return fmt.Sprintf("Every %dm", n)
}

func subscriptionCardExpiry(s *pb.Subscription, now time.Time) string {
	remaining := time.UnixMilli(s.GetUsage().GetExpireAtMs()).Sub(now)
	switch {
	case remaining <= 0:
		return "Expired"
	case remaining <= 24*time.Hour:
		return "Expires within 24 hours"
	case remaining < 7*24*time.Hour:
		return fmt.Sprintf("Expires in %d days", int(math.Ceil(remaining.Hours()/24)))
	default:
		return subscriptionExpiry(s, now)
	}
}

func (a *app) subscriptionActiveBadge(p palette, id string) {
	if key, ok := a.activeKey(); ok && key.sub == id {
		badge("Active", nil, p.healthy, p.healthySurface, 16, 0)
	}
}

func (a *app) subscriptionRefreshButton(p palette, s *pb.Subscription) ui.Element {
	busy := a.subscriptionRefreshing[s.Id]
	b := ui.ButtonBase().Key("refresh-"+s.Id).Label("Refresh "+subscriptionName(s)).Tooltip("Refresh subscription").Style(style.Width(16), style.Height(16)).Style(style.Radius(4), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer))
	b.Style(style.Hover(style.Background(p.cardHover)))
	b.Children(func() {
		if busy {
			ui.Spinner().Style(style.Width(10), style.Height(10))
		} else {
			ui.Icon(iconRefresh).Style(style.FontSize(12), style.TextColor(p.muted))
		}
	})
	b.OnClick(func() {
		defer a.refreshUI()
		if !busy {
			a.refreshSubscription(s.Id)
		}
	})
	return b
}

// cancelRefreshButton is there while the subscription is being refreshed.
func (a *app) cancelRefreshButton(p palette, s *pb.Subscription, height float32) {
	b := ui.ButtonBase().Key("cancel-refresh-"+s.Id).Label("Cancel refresh of "+subscriptionName(s)).Style(style.Height(height), style.Padding(0, 6), style.Radius(4), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer), style.Hover(style.Background(p.cardActive)))
	b.Children(func() { label("Cancel", sizeMicro, 14, 500, p.accent).Style(style.SingleLine(true)) })
	b.OnClick(func() {
		defer a.refreshUI()
		a.cancelRefresh(s.Id)
	})
}

func nodeCount(n uint32) string {
	if n == 1 {
		return "1 node"
	}
	return fmt.Sprintf("%d nodes", n)
}
