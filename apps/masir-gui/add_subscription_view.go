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

// addSubscriptionView is the Add Config page. A subscription comes first: it stays up to
// date, which a single config can't.
func (a *app) addSubscriptionView(p palette) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Ref(&a.importHeader).Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Add Config")
		})
		ui.ScrollView().Label("Config import form").Style(style.Padding(0, pageInset), style.Grow(1), style.Basis(0), style.MinHeight(0)).ScrollbarInsets(style.Pad(0, 2, 0)).Children(func() {
			ui.Column().Ref(&a.importContent).Style(style.Gap(tw(2.5)), style.Padding(0, 0, pageInset), style.NoShrink(true)).Children(func() {
				// An older daemon takes subscriptions only.
				ui.DynamicOn(binding(a, func() bool { return a.localServers }), func(both bool) {
					a.subscriptionSection(p, both)
					if both {
						cardDivider(p)
						a.configSection(p)
					}
				})
			})
		})
	})
	// Measure the entire form, not the clipped scroll viewport. A long error grows the
	// page up to the normal detail-page limit; beyond it the form scrolls. Errors sit
	// below their buttons, so they never push one out of reach.
	hs, cs := a.importHeader.Size(), a.importContent.Size()
	ui.Watch(func() [2]ui.Size { return [2]ui.Size{hs.Get(), cs.Get()} }, func(v, _ [2]ui.Size) {
		ready := v[0].Height > 0 && v[1].Height > 0
		natural := v[0].Height + v[1].Height + 2*panelBorderWidth()
		measured := max(float32(addSubscriptionHeight), min(pageOf(subscriptionDetailsPath).height, float32(math.Ceil(float64(natural)))))
		a.syncSubpageHeight(addSubscriptionPath, &a.importHeight, measured, ready)
		if a.path == addSubscriptionPath {
			a.settleHeight()
		}
	})
}

func addSectionTitle(p palette, title string) {
	label(title, sizeBody, 18, 600, p.text).Style(style.Padding(0, tw(1)))
}

func (a *app) subscriptionSection(p palette, titled bool) {
	ui.Column().Style(style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
		if titled {
			addSectionTitle(p, "Subscription")
		}
		cardBox(p, func() {
			ui.Column().Label("Subscription link fields").Style(style.Padding(tw(2), tw(2.5)), style.Gap(tw(1.5))).Children(func() {
				nameIn := labeledInput(p, "sub-name", "Label (Optional)", &a.subName, "e.g. My Server Group", iconTag, p.muted, inputHeight, nil, a)
				nameIn.OnSubmit(func() { a.addSubscription(); a.refreshUI() })
				enter := field(p, "sub-url", "Subscription URL", &a.subURL, "https://example.com/sub/...", iconLink, p.muted, func() {
					iconButton("paste", iconClipboard, "Paste from clipboard", p, iconXS, variantSubtle, 14).OnClick(func() {
						defer a.refreshUI()
						if s := readClipboard(); s != "" {
							a.subURL = s
						}
					})
				}, a).AutoFocus() // the label is optional, the link isn't
				enter.OnSubmit(func() { a.addSubscription(); a.refreshUI() })
			})
		})
		// Anyone can send a masir:// link, so say where it goes before it is imported.
		ui.DynamicOn(binding(a, func() string {
			if !a.subFromLink {
				return ""
			}
			return "Opened from a link" + linkHost(a.subURL) + ". Import it only if you trust where it came from."
		}), func(text string) {
			if text != "" {
				label(text, sizeCaption, 15, 400, p.muted).Style(style.Padding(0, tw(1)))
			}
		})
		ui.Dynamic(func() {
			a.uiRevision.Get()
			text := "Import Subscription"
			if a.subBusy {
				text = "Importing & Parsing..."
			}
			ui.Row().Style(style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
				designButton("import", text, true, strings.TrimSpace(a.subURL) == "" || a.configBusy, a.subBusy, p, inputHeight, sizeSubhead, 12, inputRadius).Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).OnClick(func() {
					defer a.refreshUI()
					a.addSubscription()
				})
				if a.subBusy {
					designButton("cancel-import", "Cancel", false, false, false, p, inputHeight, sizeSubhead, 12, inputRadius).OnClick(func() {
						defer a.refreshUI()
						a.cancelImport()
					})
				}
			})
		})
		a.addError(p, "Subscription import error", func() string { return a.subError })
	})
}

func (a *app) addError(p palette, name string, text func() string) {
	ui.DynamicOn(binding(a, text), func(message string) {
		if message == "" {
			return
		}
		ui.Row().Label(name).Style(style.Gap(tw(1.5)), style.Padding(tw(1.5), tw(2.5)), style.Radius(inputRadius), style.Background(p.errorSurface), style.BorderWidth(1), style.BorderColor(p.errorBorder)).Children(func() {
			label(message, sizeCaption, 15, 400, p.errorC).Selectable()
		})
	})
}
