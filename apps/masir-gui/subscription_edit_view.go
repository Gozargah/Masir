package main

import (
	"strconv"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *app) openSubscriptionEdit() {
	s := a.selectedSubscription()
	st := &a.subscriptionPage
	if s == nil || st.busy || a.subscriptionRefreshing[s.Id] {
		return
	}
	st.name, st.url, st.interval = s.Name, s.Url, strconv.FormatUint(uint64(s.CustomUpdateIntervalMinutes), 10)
	st.removing, st.err, st.editHeight = false, "", 0
	a.openPage(editSubscriptionPath)
}

func (a *app) subscriptionEditView(p palette) {
	st := &a.subscriptionPage
	page := ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill))
	layout := &struct{ header, content ui.Element }{}
	page.Children(func() {
		header := ui.Column().Ref(&layout.header).Style(style.Padding(pageInset, pageInset, 0)).Style(style.NoShrink(true))
		header.Children(func() { a.pageHeader(p, "Edit Subscription") })
		if a.selectedSubscription() == nil {
			label("This subscription is no longer available.", sizeBody, 18, 400, p.muted).Style(style.Padding(0, pageInset))
			return
		}
		ui.ScrollView().Style(style.Padding(0, pageInset, pageInset)).ScrollbarInsets(style.Pad(0, 2, 0)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			form := ui.Column().Ref(&layout.content).Label("Subscription edit content").Style(style.Gap(10), style.NoShrink(true))
			form.Children(func() {
				cardBox(p, func() {
					ui.Column().Style(style.Padding(10), style.Gap(10)).Children(func() {
						busy := binding(a, func() bool { return st.busy })
						nameIn := labeledInput(p, "edit-sub-name", "Name", &st.name, "Name", iconTag, p.muted, inputHeight, nil, a).AutoFocus()
						nameIn.Disabled(busy)
						urlIn := field(p, "edit-sub-url", "URL", &st.url, "https://…", iconLink, p.muted, nil, a)
						urlIn.Disabled(busy)
						intervalIn := field(p, "edit-sub-interval", "Interval (minutes; 0 = automatic)", &st.interval, "0", iconClock, p.muted, nil, a)
						intervalIn.Disabled(busy)
						for _, in := range []*textControl{nameIn, urlIn, intervalIn} {
							in.OnSubmit(a.saveSubscription)
						}
					})
				})
				ui.Dynamic(func() {
					a.uiRevision.Get()
					if st.err != "" {
						label(st.err, sizeCaption, 15, 400, p.errorC)
					}
				})
				ui.DynamicOn(binding(a, func() bool { return st.busy }), func(busy bool) {
					button("save-subscription", "Save changes", true, false, busy, p).OnClick(func() {
						defer a.refreshUI()
						a.saveSubscription()
					})
					button("cancel-edit", "Cancel", false, false, false, p).OnClick(func() {
						defer a.refreshUI()
						if st.busy { // the save, not the edit
							a.cancelSave()
							return
						}
						a.goBack()
					})
				})
			})
		})
	})
	// Handles read committed layout in this page's own engine, independent
	// of build order and the scroll container's deferred child build.
	hs, cs := layout.header.Size(), layout.content.Size()
	ui.Watch(func() [2]ui.Size { return [2]ui.Size{hs.Get(), cs.Get()} }, func(v, _ [2]ui.Size) {
		ready := v[0].Height > 0 && v[1].Height > 0
		measured := min(pageOf(subscriptionDetailsPath).height, v[0].Height+v[1].Height+pageInset)
		if ready {
			a.syncSubpageHeight(editSubscriptionPath, &st.editHeight, measured, true)
		}
		if a.path == editSubscriptionPath {
			a.settleHeight()
		}
	})
}
