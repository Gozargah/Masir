package main

import (
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The panel closes on a click outside it. What was written in the rule editor is there
// again when the same editor opens next, until the person saves it or leaves it.
func TestAHalfWrittenRuleSurvivesThePanelClosing(t *testing.T) {
	newApp := func() *app {
		f := &ruleEditorDaemon{fakeDaemon: ukServers()}
		a := newTestApp(f.fakeDaemon)
		a.d = f
		return a
	}
	closePanel := func(a *app) { (&shell{a: a}).stop() }
	write := func(a *app) {
		a.rulePage.target = "direct"
		a.rulePage.values["ip"] = "10.0.0.0/8"
	}
	kept := func(t *testing.T, a *app, want bool) {
		t.Helper()
		if got := a.rulePage.target == "direct" && a.rulePage.values["ip"] == "10.0.0.0/8"; got != want {
			t.Fatalf("kept = %v, want %v: target %q, values %v", got, want, a.rulePage.target, a.rulePage.values)
		}
	}
	edit := func(a *app) { a.editRule(a.ruleByTag("r2")) }

	for name, open := range map[string]func(*app){"new": (*app).newRule, "edit": edit} {
		t.Run(name, func(t *testing.T) {
			a := newApp()
			open(a)
			write(a)
			closePanel(a)
			if a.path != mainPath {
				t.Fatalf("the panel stays on %s", a.path)
			}
			open(a)
			kept(t, a, true)
			// Closing again without another change still keeps it.
			closePanel(a)
			open(a)
			kept(t, a, true)

			tt := tester(a)
			if err := tt.Click("Cancel"); err != nil {
				t.Fatal(err)
			}
			closePanel(a)
			open(a)
			kept(t, a, false)

			write(a)
			closePanel(a)
			open(a)
			a.saveRule()
			if a.path == ruleEditPath {
				t.Fatalf("not saved: %s", a.rulePage.err)
			}
			closePanel(a)
			if a.ruleDraft != nil {
				t.Fatal("a saved rule left a draft")
			}
		})
	}

	t.Run("another editor", func(t *testing.T) {
		a := newApp()
		a.newRule()
		write(a)
		closePanel(a)
		edit(a)
		kept(t, a, false)
		a.goBack()
		a.newRule()
		kept(t, a, true)
	})

	t.Run("unchanged", func(t *testing.T) {
		a := newApp()
		edit(a)
		closePanel(a)
		a.newRule()
		closePanel(a)
		if a.ruleDraft != nil {
			t.Fatalf("an untouched editor left a draft: %+v", a.ruleDraft)
		}
	})

	t.Run("unfinished entry", func(t *testing.T) {
		a := newApp()
		// It is in the field of the page that was open, for which the editor is there again.
		a.newRule()
		a.openRulePick("domain")
		a.rulePage.pick.text = "intranet.exam"
		closePanel(a)
		a.newRule()
		if a.path != ruleEditPath || !a.rulePage.restored {
			t.Fatalf("on %s, restored %v", a.path, a.rulePage.restored)
		}
		a.openRulePick("domain")
		if a.rulePage.pick.text != "intranet.exam" {
			t.Fatalf("the field holds %q", a.rulePage.pick.text)
		}
		// A word that only searches isn't part of a rule.
		a.goBack()
		a.goBack()
		a.newRule()
		a.openRulePick("domain")
		a.rulePage.pick.text = "bank"
		closePanel(a)
		if a.ruleDraft != nil {
			t.Fatalf("kept a search: %+v", a.ruleDraft.pick)
		}
	})

	t.Run("on a page over the editor", func(t *testing.T) {
		a := newApp()
		a.newRule()
		write(a)
		a.openRulePage(ruleMorePath)
		a.openRulePick("protocol")
		closePanel(a)
		a.newRule()
		kept(t, a, true)
		tt := tester(a)
		if !tt.HasText("Picked up where you left off") {
			t.Fatalf("the page doesn't say so: %q", tt.Texts())
		}
		if err := tt.Click("Start over"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		kept(t, a, false)
		if tt.HasText("Picked up where you left off") || !tt.HasText("WHAT IS IT ABOUT?") {
			t.Fatalf("the page isn't empty: %q", tt.Texts())
		}
	})

	t.Run("behind Settings", func(t *testing.T) {
		a := newApp()
		a.newRule()
		write(a)
		a.openPage(settingsPath)
		closePanel(a)
		a.newRule()
		kept(t, a, true)
		a.goBack()
		a.openPage(settingsPath)
		closePanel(a)
		a.newRule()
		kept(t, a, false)
	})

	t.Run("rule changed meanwhile", func(t *testing.T) {
		a := newApp()
		edit(a)
		write(a)
		closePanel(a)
		changed := proto.Clone(a.ruleByTag("r2")).(*pb.RoutingRule)
		changed.RuleJson = `{"port":"443"}`
		a.editRule(changed)
		kept(t, a, false)
		if a.rulePage.values["port"] != "443" {
			t.Fatalf("values %v, want the rule as it is now", a.rulePage.values)
		}
		closePanel(a)
		edit(a)
		kept(t, a, false)
	})

	t.Run("save failed after closing", func(t *testing.T) {
		a := newApp()
		a.d.(*ruleEditorDaemon).err = errFake
		a.newRule()
		write(a)
		release := held(a)
		a.saveRule()
		closePanel(a)
		release()
		a.newRule()
		kept(t, a, true)
	})
}

// On Windows and Linux the panel stays open beside a browser, so a masir://import link can
// arrive over the rule editor.
func TestAnImportLinkKeepsAHalfWrittenRule(t *testing.T) {
	for name, over := range map[string]func(*app){
		"in the editor":   func(*app) {},
		"behind Settings": func(a *app) { a.openPage(settingsPath) },
	} {
		t.Run(name, func(t *testing.T) {
			f := &ruleEditorDaemon{fakeDaemon: ukServers()}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.newRule()
			a.rulePage.values["port"] = "443"
			over(a)
			a.startImportSubscription("https://example.com/sub", "Sub", 0)
			if a.path != addSubscriptionPath {
				t.Fatalf("the link opened %s", a.path)
			}
			if a.ruleCovered {
				t.Fatal("the import page counts as open over the editor it replaced")
			}
			a.goBack()
			a.newRule()
			if a.rulePage.values["port"] != "443" {
				t.Fatalf("the rule is lost: %v", a.rulePage.values)
			}
		})
	}
}

// Only one draft is kept, and the last one written is the one to keep.
func TestAFailedSaveLeavesANewerDraft(t *testing.T) {
	newApp := func() *app {
		f := &ruleEditorDaemon{fakeDaemon: ukServers(), err: errFake}
		a := newTestApp(f.fakeDaemon)
		a.d = f
		return a
	}
	closePanel := func(a *app) { (&shell{a: a}).stop() }
	// older and newer are told apart by the addresses in them.
	const older, newer = "10.1.0.0/16", "10.2.0.0/16"
	write := func(a *app, ip string) {
		a.rulePage.target = "direct"
		a.rulePage.values["ip"] = ip
	}

	t.Run("written after the save", func(t *testing.T) {
		a := newApp()
		a.editRule(a.ruleByTag("r2"))
		write(a, older)
		release := held(a)
		a.saveRule()
		closePanel(a)
		a.newRule()
		write(a, newer)
		closePanel(a)
		release()
		if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != "Couldn't save the rule" {
			t.Fatalf("notices %q", a.notices)
		}
		a.newRule()
		if a.rulePage.values["ip"] != newer {
			t.Fatalf("the new rule opens with %q, want what was written last", a.rulePage.values["ip"])
		}
	})

	// A draft from before the save is the older one, whether or not it was opened since.
	for _, opened := range []bool{false, true} {
		t.Run("written before the save", func(t *testing.T) {
			a := newApp()
			a.editRule(a.ruleByTag("r2"))
			write(a, older)
			closePanel(a)
			a.newRule()
			write(a, newer)
			release := held(a)
			a.saveRule()
			closePanel(a)
			if opened {
				a.editRule(a.ruleByTag("r2"))
			}
			release()
			a.newRule()
			if a.rulePage.values["ip"] != newer {
				t.Fatalf("the new rule opens with %q, want what was written last", a.rulePage.values["ip"])
			}
		})
	}
}
