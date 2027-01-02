package main

import "testing"

// On macOS the panel closes as soon as the person clicks another app. A save that fails
// after that has no page left to say so on, so it waits as a notice, and never touches
// what the person has opened since.
func TestAFailureAfterThePanelClosedIsReported(t *testing.T) {
	rule := func(t *testing.T) *app {
		f := &ruleEditorDaemon{fakeDaemon: ukServers(), err: errFake}
		f.failRemove = errFake
		a := newTestApp(f.fakeDaemon)
		a.d = f
		a.editRule(a.ruleByTag("r2"))
		a.rulePage.target = "block"
		return a
	}
	subscription := func(t *testing.T) *app {
		f := &featureDaemon{fakeDaemon: ukServers(), alterErr: errFake, removeErr: errFake}
		f.subs[0].Url = "https://provider.example/sub"
		a := newTestApp(f.fakeDaemon)
		a.d = f
		a.openSubscription("s1")
		a.openSubscriptionEdit()
		return a
	}
	for _, tc := range []struct {
		name, title string
		open        func(*testing.T) *app
		act         func(*app)
		reopen      func(*app)
		draft       func(*app) (busy bool, err string)
	}{
		{"save rule", "Couldn't save the rule", rule, (*app).saveRule,
			func(a *app) { a.editRule(a.ruleByTag("r2")) },
			func(a *app) (bool, string) { return a.rulePage.busy, a.rulePage.err }},
		{"remove rule", "Couldn't remove the rule", rule, (*app).deleteSelectedRule,
			func(a *app) { a.editRule(a.ruleByTag("r2")) },
			func(a *app) (bool, string) { return a.rulePage.busy, a.rulePage.err }},
		{"edit subscription", "Couldn't save the subscription", subscription, (*app).saveSubscription,
			func(a *app) { a.openSubscription("s1"); a.openSubscriptionEdit() },
			func(a *app) (bool, string) { return a.subscriptionPage.busy, a.subscriptionPage.err }},
		{"remove subscription", "Couldn't remove the subscription", subscription,
			func(a *app) { a.subscriptionAction("remove", nil) },
			func(a *app) { a.openSubscription("s1"); a.openSubscriptionEdit() },
			func(a *app) (bool, string) { return a.subscriptionPage.busy, a.subscriptionPage.err }},
		{"reset the servers' order", "Couldn't reset the order", func(t *testing.T) *app {
			a, d, _ := orderedServers(t)
			d.refuseReset = errFake
			a.openSubscription("a")
			return a
		}, func(a *app) { a.subscriptionAction("reset-order", nil) },
			func(a *app) { a.openSubscription("a") },
			func(a *app) (bool, string) { return a.subscriptionPage.busy, a.subscriptionPage.err }},
		{"rename server", "Couldn't rename the server", func(t *testing.T) *app {
			a, d, _ := newLocalApp(t, "Mine")
			d.alterErr = errFake
			a.openServerRename(serverKey{"local", "ownMine"})
			return a
		}, (*app).renameServer,
			func(a *app) { a.openServerRename(serverKey{"local", "ownMine"}) },
			func(a *app) (bool, string) { return a.serverRename.busy, a.serverRename.err }},
	} {
		for _, reopened := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				a := tc.open(t)
				release := held(a)
				tc.act(a)
				if busy, _ := tc.draft(a); !busy {
					t.Fatal("nothing was sent")
				}
				a.resetForOpen()
				if reopened {
					tc.reopen(a)
				}
				release()
				if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != tc.title {
					t.Fatalf("notices %q", a.notices)
				}
				if busy, err := tc.draft(a); reopened && (busy || err != "") {
					t.Fatalf("the late reply reached the new draft: busy=%v err=%q", busy, err)
				}
			})
		}
	}
}
