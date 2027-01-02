package main

import (
	"strings"

	masirstyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// pagePath is where a page lives in the router, and its key in the table below.
type pagePath string

const (
	ruleEditPath            pagePath = "/rules/edit"
	ruleAppPath             pagePath = "/rules/edit/app"
	ruleWebsitePath         pagePath = "/rules/edit/website"
	ruleMatchPath           pagePath = "/rules/edit/match"
	ruleCountryPath         pagePath = "/rules/edit/country"
	ruleCountryPartPath     pagePath = "/rules/edit/country/part"
	ruleAddressPath         pagePath = "/rules/edit/address"
	rulePortPath            pagePath = "/rules/edit/port"
	ruleTrafficPath         pagePath = "/rules/edit/traffic"
	ruleDevicePath          pagePath = "/rules/edit/device"
	ruleSourcePortPath      pagePath = "/rules/edit/source-port"
	ruleMorePath            pagePath = "/rules/edit/more"
	ruleServerPath          pagePath = "/rules/edit/server"
	ruleMissingPath         pagePath = "/rules/edit/missing"
	subscriptionsPath       pagePath = "/subscriptions"
	subscriptionDetailsPath pagePath = "/subscriptions/details"
	mainPath                pagePath = "/"
	settingsPath            pagePath = "/settings"
	addSubscriptionPath     pagePath = "/subscriptions/add"
	editSubscriptionPath    pagePath = "/subscriptions/details/edit"
	onboardingPath          pagePath = "/onboarding"
	renameServerPath        pagePath = "/servers/rename"
	troubleshootingPath     pagePath = "/troubleshooting"
)

// page is one page of the panel: where the router shows it, how tall it opens
// over the main page, what it does as it opens and closes, and how it draws itself. A new
// page is one row here and its build method; openPage, syncPage and the
// router's view all read the same table.
type page struct {
	path   pagePath
	title  string
	height float32 // sub pages: how tall they must be
	enter  func(*app)
	leave  func(*app) // also when the panel closes on the page
	build  func(*app, palette)
	main   bool
}

var pages []page

func init() {
	// In init, not a package-level initializer: the page builders reach
	// the height code, which reads this table back.
	pages = []page{
		{
			path:   mainPath,
			title:  "Masir",
			height: 0,
			enter:  nil,
			build:  (*app).mainView,
			main:   true,
		},
		{path: ruleEditPath, title: "Rule", height: ruleEditHeight, build: (*app).ruleEditView},
		{path: ruleAppPath, title: "Which app?", height: rulePickHeight, build: (*app).ruleAppView},
		{path: ruleWebsitePath, title: "Which website?", height: rulePickHeight, build: (*app).ruleWebsiteView},
		{path: ruleMatchPath, title: "How does it match?", height: rulePickHeight, build: (*app).ruleMatchView},
		{path: ruleCountryPath, title: "Which country?", height: rulePickHeight, build: (*app).ruleCountryView},
		{path: ruleCountryPartPath, title: "Which part of it?", height: rulePickHeight, build: (*app).ruleCountryPartView},
		{path: ruleAddressPath, title: "Which address?", height: rulePickHeight, build: (*app).ruleAddressView},
		{path: rulePortPath, title: "Which port?", height: rulePickHeight, build: (*app).rulePortView},
		{path: ruleTrafficPath, title: "Which kind of traffic?", height: rulePickHeight, build: (*app).ruleTrafficView},
		{path: ruleDevicePath, title: "Which device?", height: rulePickHeight, build: (*app).ruleDeviceView},
		{path: ruleSourcePortPath, title: "Which port?", height: rulePickHeight, build: (*app).ruleSourcePortView},
		{path: ruleMorePath, title: "Only when…", height: rulePickHeight, build: (*app).ruleMoreView},
		{path: ruleServerPath, title: "Which server?", height: rulePickHeight, build: (*app).ruleServerView},
		{path: ruleMissingPath, title: "If it's removed", height: rulePickHeight, build: (*app).ruleMissingView},
		{path: subscriptionsPath, title: "Subscriptions", height: 520, build: (*app).subscriptionsView},
		{path: subscriptionDetailsPath, title: "Subscription", height: 560, build: (*app).subscriptionDetailsView},
		{path: renameServerPath, title: "Rename Server", height: renameServerHeight, build: (*app).renameServerView},
		{path: editSubscriptionPath, title: "Edit Subscription", height: subscriptionEditHeight, build: (*app).subscriptionEditView},
		{
			path:   settingsPath,
			title:  "Settings",
			height: settingsHeight,
			enter:  (*app).enterSettings,
			build:  (*app).settingsView,
			main:   false,
		},
		{
			path:   addSubscriptionPath,
			title:  "Add Config",
			height: addSubscriptionHeight,
			enter:  nil,
			build:  (*app).addSubscriptionView,
			main:   false,
		},
		{
			path:   onboardingPath,
			title:  "Welcome",
			height: onboardingHeight,
			enter:  (*app).enterOnboarding,
			build:  (*app).onboardingView,
			main:   false,
		},
		{
			path:   troubleshootingPath,
			title:  "Troubleshooting",
			height: troubleshootingHeight,
			enter:  (*app).runChecks,
			leave:  (*app).stopChecks,
			build:  (*app).troubleshootingView,
		},
	}
}

// returns the page at a path.
func pageOf(s pagePath) page {
	for _, pg := range pages {
		if pg.path == s {
			return pg
		}
	}
	return pages[0]
}

// pageAt returns the page the router shows at path.
func pageAt(path pagePath) (page, bool) {
	for _, pg := range pages {
		if pg.path == path {
			return pg, true
		}
	}
	return page{}, false
}

// installRouter gives a router the panel's page behavior. The app places the
// two pages of a change itself, with the panel's own page spring, so the router
// only needs to keep them both built for as long as that spring takes. A router
// is made again after the popover closes, so this belongs here.
func (a *app) installRouter() {
	a.router = ui.NewRouter("/")
	a.router.Animation = &ui.Animation{Duration: pageMotionDuration, Ease: easeApp}
	if a.motion.instant {
		a.router.Transition = ui.PageNone
	}
	setPageTransition(a)
	// The router starts on the main page, and so does the panel. The field's
	// zero value is no page at all, which every "is this a sub page" test would
	// read as one; a router is made before the first frame, so it lands here.
	a.setPath(mainPath)
	a.lastSub = mainPath
	a.subpageMove = false
	a.motion.detail = spring{}
}

// setPath changes the page shown, and ends what the one it leaves was doing.
func (a *app) setPath(p pagePath) {
	if leave := pageOf(a.path).leave; leave != nil && a.path != p {
		leave(a)
	}
	a.path = p
}

// resetRouter puts the router back at the main page with an empty history:
// closing the panel is not a page to come back to, so Back has nowhere to go
// when it opens again.
func (a *app) resetRouter() {
	a.navRev++
	a.stopFastest()
	a.ruleSession++ // the history is gone, and a rule page in it with it
	if a.router.Path() == string(mainPath) && !a.router.CanGoBack() && !a.router.CanGoForward() {
		return
	}
	a.installRouter()
	a.refreshUI()
}

// openPage goes to a page through the router. A page opening from the main one asks for
// its height in the click's frame; a window that follows the springs takes it a frame at a
// time instead, from the page syncPage reads.
func (a *app) openPage(s pagePath) { a.openLocation(string(pageOf(s).path)) }

// openLocation is openPage for a page's path with a query, which the router keeps with
// that entry of its history.
func (a *app) openLocation(loc string) {
	defer a.refreshUI()
	a.router.Push(loc)
	a.syncPage()
	a.requestHeight()
}

// syncPage takes the page shown from the router, so the height that follows it knows
// which page is on screen after a push, Back, or the router's own history keys. Entering a
// page refreshes what it shows.
func (a *app) syncPage() {
	p := pagePath(a.router.Path())
	pg, ok := pageAt(p)
	if !ok {
		pg = pages[0]
	}
	if a.path == pg.path {
		return
	}
	a.navRev++
	a.stopFastest()
	a.closeMenu()
	a.leaveNotices()
	a.fromHeight = a.windowHeight()
	if a.path == mainPath && a.starPromptShown {
		// Returning from a subpage must not repeat this session's invitation.
		a.starPromptEligible = false
	}
	a.subpageMove = !pageOf(a.path).main && !pg.main
	a.motion.detail = spring{}
	if a.subpageMove {
		a.motion.detail.target = 1
		if a.motion.instant {
			a.motion.detail.x = 1
		}
	}
	// A page pushed over the editor leaves it to come back to; Back leaves it for good. The
	// pages it picks on are always over it, Back to one of them too.
	a.ruleCovered = (a.path == ruleEditPath || a.ruleCovered) && pg.path != ruleEditPath && (isRulePage(pg.path) || !a.router.CanGoForward())
	if pg.path == ruleEditPath && isRulePage(a.path) {
		a.rulePage.pick = rulePickState{}
	}
	a.setPath(pg.path)
	if !pg.main {
		a.lastSub = pg.path
	}
	a.toHeight = a.restHeight()
	if !a.motion.instant {
		a.holdPage = true // build the pages at rest, then let the spring go
	}
	if pg.enter != nil {
		pg.enter(a)
	}
}

// goBack returns through page history and sizes the window with its page spring.
func (a *app) goBack() {
	defer a.refreshUI()
	if a.path == ruleEditPath && a.rulePage.busy {
		return
	}
	if a.path == editSubscriptionPath {
		if a.subscriptionPage.busy {
			return
		}
		a.subscriptionPage.err = ""
	}
	if a.path == renameServerPath && a.serverRename.busy {
		return
	}
	if a.path == subscriptionDetailsPath && a.subscriptionPage.busy {
		return
	}
	if a.path == ruleEditPath {
		a.rulePage.removing = false
	}
	a.router.Back()
	a.syncPage()
	// The editor's own save or removal was answered while another page was over it.
	if a.path == ruleEditPath && (a.rulePage.saved || a.rulePage.removed) && a.router.CanGoBack() {
		a.router.Back()
		a.syncPage()
	}
	a.requestHeight()
}

// isRulePage reports whether a page is the rule editor or one it picks on.
func isRulePage(path pagePath) bool { return strings.HasPrefix(string(path), string(ruleEditPath)) }

// pageTransition places the two pages of a router change the way the two
// hand-placed layers did: the page going out and the one coming in move a full
// panel width in step, each fading with the move. The position comes from the
// panel's page spring, which aimMotion steps from the frame clock, so a slow
// frame slows the change instead of skipping part of it, and the window height
// follows the same spring.
func (a *app) pageTransition(in, out ui.Element, _ float32, dir int) {
	// Install bindings once. The retained router owns and disposes them at rest.
	pose := func(el ui.Element, x, opacity func() float32) {
		// A page is as tall as the window is while the springs move: its
		// footer stays at the visible bottom instead of waiting below the
		// window for the height to arrive.
		h := func() float64 { a.uiFrame.Get(); return float64(a.windowHeight()) }
		el.Style(masirstyle.Position(masirstyle.Absolute), masirstyle.Top(0), masirstyle.Width(panelWidth), masirstyle.Height(h), masirstyle.X(frameBinding(a, func() float64 { return float64(x()) })), masirstyle.Opacity(frameBinding(a, func() float64 { return float64(opacity()) })))
	}
	if a.subpageMove || dir == 0 {
		direction := float32(dir)
		pose(in, func() float32 { return direction * (1 - a.motion.detail.x) * panelWidth }, func() float32 { return a.motion.detail.x })
		pose(out, func() float32 { return -direction * a.motion.detail.x * panelWidth }, func() float32 { return 1 - a.motion.detail.x })
		return
	}
	main, sub := out, in
	if dir < 0 {
		main, sub = in, out
	}
	pose(main, func() float32 { return -a.motion.page.x * panelWidth }, func() float32 { return 1 - a.motion.page.x })
	pose(sub, func() float32 { return (1 - a.motion.page.x) * panelWidth }, func() float32 { return a.motion.page.x })
}
