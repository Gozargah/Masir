package main

import (
	"math"
	"net/url"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// linkHost is " to <host>" for a readable link, so a long URL can't hide where it goes.
func linkHost(raw string) string {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" {
		return " to " + u.Host
	}
	return ""
}

func (a *app) addSubscriptionView(p palette) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Ref(&a.importHeader).Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Add Subscription")
		})
		ui.ScrollView().Label("Subscription import form").Style(style.Padding(0, pageInset), style.Grow(1), style.Basis(0), style.MinHeight(0)).ScrollbarInsets(style.Pad(0, 2, 0)).Children(func() {
			content := ui.Column().Ref(&a.importContent).Style(style.Gap(tw(2.5)), style.NoShrink(true))

			content.Children(func() {
				cardBox(p, func() {
					ui.Column().Label("Subscription link fields").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(2.5))).Children(func() {
						nameIn := labeledInput(p, "sub-name", "Label (Optional)", &a.subName, "e.g. My Server Group", iconTag, p.muted, inputHeight, nil, a).AutoFocus()
						nameIn.OnSubmit(func() { a.addSubscription(); a.refreshUI() })
						enter := field(p, "sub-url", "Subscription URL", &a.subURL, "https://example.com/sub/...", iconLink, p.muted, func() {
							iconButton("paste", iconClipboard, "Paste from clipboard", p, iconXS, variantSubtle, 14).OnClick(func() {
								defer a.refreshUI()
								if s := readClipboard(); s != "" {
									a.subURL = s
								}
							})
						}, a)
						enter.OnSubmit(func() { a.addSubscription(); a.refreshUI() })
					})
				})

				ui.Dynamic(func() {
					a.uiRevision.Get()
					text := "Supports standard V2Ray/Xray subscription links."
					if a.subFromLink {
						text = "Opened from a link" + linkHost(a.subURL) + ". Import it only if you trust where it came from."
					}
					label(text, sizeCaption, 15, 400, p.muted).Style(style.Padding(0, tw(1)))
				})
				ui.Dynamic(func() {
					a.uiRevision.Get()
					if a.subError != "" {
						ui.Row().Label("Subscription import error").Style(style.Gap(tw(1.5)), style.Padding(tw(2.5), tw(3)), style.Radius(cardRadius), style.Background(p.errorSurface), style.BorderWidth(1), style.BorderColor(p.errorBorder)).Children(func() {
							label(a.subError, sizeCaption, 15, 400, p.errorC).Selectable()
						})
					}
				})

			})
		})
		// An error can grow the form; keep its action reachable at the panel's foot.
		ui.Column().Ref(&a.importFooter).Style(style.Padding(8, pageInset, pageInset)).Style(style.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				a.uiRevision.Get()
				text := "Import Subscription"
				if a.subBusy {
					text = "Importing & Parsing..."
				}
				button("import", text, true, strings.TrimSpace(a.subURL) == "", a.subBusy, p, cardRadius).OnClick(func() {
					defer a.refreshUI()
					a.addSubscription()
				})
			})

		})
	})
	// Measure the entire form, not the clipped scroll viewport. A long error
	// grows the page up to the normal detail-page limit; beyond it the form
	// scrolls while Import stays fixed and reachable.
	hs, cs, fs := a.importHeader.Size(), a.importContent.Size(), a.importFooter.Size()
	ui.Watch(func() [3]ui.Size { return [3]ui.Size{hs.Get(), cs.Get(), fs.Get()} }, func(v, _ [3]ui.Size) {
		ready := v[0].Height > 0 && v[1].Height > 0 && v[2].Height > 0
		natural := v[0].Height + v[1].Height + v[2].Height + 2*panelBorderWidth()
		measured := max(float32(addSubscriptionHeight), min(pageOf(subscriptionDetailsPath).height, float32(math.Ceil(float64(natural)))))
		a.syncSubpageHeight(addSubscriptionPath, &a.importHeight, measured, ready)
		if a.path == addSubscriptionPath {
			a.settleHeight()
		}
	})
}
