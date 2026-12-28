package main

import (
	"strings"
	"testing"
)

// Settings opens from the tray and from a shortcut, so it can land over a rule page whose
// save or removal is still out. The answer then belongs to a page that is not on screen
// but is still the one Back returns to.
func TestARuleAnswerUnderAnotherPageUnlocksItsPage(t *testing.T) {
	newApp := func() (*app, *ruleEditorDaemon) {
		f := &ruleEditorDaemon{fakeDaemon: ukServers()}
		a := newTestApp(f.fakeDaemon)
		a.d = f
		return a, f
	}
	noticed := func(a *app, title string) bool {
		for _, notice := range a.notices {
			if strings.HasPrefix(notice, title) {
				return true
			}
		}
		return false
	}
	write := func(a *app) {
		a.rulePage.name, a.rulePage.target = "Work", "direct"
		a.rulePage.values["ip"] = "10.0.0.0/8"
	}

	t.Run("saved", func(t *testing.T) {
		a, f := newApp()
		a.newRule()
		write(a)
		release := held(a)
		a.saveRule()
		a.openPage(settingsPath)
		release()
		if f.add == nil || a.ruleByTag("Work") == nil {
			t.Fatal("the rule wasn't saved")
		}
		if a.rulePage.busy {
			t.Fatal("the editor is still waiting for an answer that came")
		}
		// Saving leaves the editor, so Back from Settings does not return to it.
		a.goBack()
		if a.path != mainPath {
			t.Fatalf("Back went to %s, want the page the save leaves for", a.path)
		}
		if a.ruleDraft != nil {
			t.Fatal("a saved rule left a draft")
		}
	})

	t.Run("saved from its details", func(t *testing.T) {
		a, f := newApp()
		a.openRule(a.ruleByTag("r2"))
		a.editRule(a.ruleByTag("r2"))
		write(a)
		release := held(a)
		a.saveRule()
		a.openPage(settingsPath)
		release()
		if f.alter == nil || a.ruleByTag("Work") == nil {
			t.Fatal("the rule wasn't saved")
		}
		a.goBack()
		if a.path != ruleDetailsPath || a.rulePage.busy {
			t.Fatalf("Back went to %s, busy %v", a.path, a.rulePage.busy)
		}
		if a.ruleReview.original != "Work" || a.rulePage.original != "Work" {
			t.Fatalf("the details show %q and act on %q, want the saved rule", a.ruleReview.original, a.rulePage.original)
		}
		// The details stay: only the editor was left.
		a.openPage(settingsPath)
		a.goBack()
		if a.path != ruleDetailsPath {
			t.Fatalf("Back from Settings left the details for %s", a.path)
		}
	})

	// Back can return to the page before its answer does. The answer then finds its page
	// on screen, and does what it does there.
	t.Run("saved after coming back", func(t *testing.T) {
		a, _ := newApp()
		a.newRule()
		write(a)
		release := held(a)
		a.saveRule()
		a.openPage(settingsPath)
		a.goBack()
		if a.path != ruleEditPath {
			t.Fatalf("on %s, want the editor", a.path)
		}
		release()
		if a.path != mainPath || a.ruleByTag("Work") == nil || a.rulePage.busy {
			t.Fatalf("the save left %s, busy %v", a.path, a.rulePage.busy)
		}
	})

	t.Run("removed after coming back", func(t *testing.T) {
		a, _ := newApp()
		a.openRule(a.ruleByTag("r2"))
		a.editRule(a.ruleByTag("r2"))
		release := held(a)
		a.deleteSelectedRule()
		a.openPage(settingsPath)
		a.goBack()
		release()
		if a.path != mainPath || a.ruleByTag("r2") != nil {
			t.Fatalf("the removal left %s", a.path)
		}
	})

	t.Run("save failed", func(t *testing.T) {
		a, f := newApp()
		f.err = errFake
		a.newRule()
		write(a)
		release := held(a)
		a.saveRule()
		a.openPage(settingsPath)
		release()
		if a.rulePage.busy {
			t.Fatal("the editor is still waiting for an answer that came")
		}
		if !noticed(a, "Couldn't save the rule") {
			t.Fatalf("no word of the failure on the page that is showing: %q", a.notices)
		}
		a.goBack()
		if a.path != ruleEditPath || a.rulePage.name != "Work" || a.rulePage.values["ip"] != "10.0.0.0/8" || a.rulePage.err == "" {
			t.Fatalf("Back went to %s with name %q, values %v, error %q", a.path, a.rulePage.name, a.rulePage.values, a.rulePage.err)
		}
		// The editor works again.
		f.err = nil
		a.saveRule()
		release()
		if a.path != mainPath || a.ruleByTag("Work") == nil {
			t.Fatalf("a second save left %s: %s", a.path, a.rulePage.err)
		}
	})

	t.Run("removed", func(t *testing.T) {
		a, f := newApp()
		a.openRule(a.ruleByTag("r2"))
		a.editRule(a.ruleByTag("r2"))
		release := held(a)
		a.deleteSelectedRule()
		a.openPage(settingsPath)
		release()
		if !f.called("remove r2") || a.ruleByTag("r2") != nil {
			t.Fatal("the rule wasn't removed")
		}
		// Neither the editor nor the details of a rule that is gone are worth returning to.
		a.goBack()
		if a.path != mainPath {
			t.Fatalf("Back went to %s, want the rules", a.path)
		}
	})

	t.Run("removal failed", func(t *testing.T) {
		a, f := newApp()
		f.failRemove = errFake
		a.openRule(a.ruleByTag("r2"))
		release := held(a)
		a.deleteSelectedRule()
		a.openPage(settingsPath)
		release()
		if a.rulePage.busy {
			t.Fatal("the details are still waiting for an answer that came")
		}
		if !noticed(a, "Couldn't remove the rule") {
			t.Fatalf("no word of the failure on the page that is showing: %q", a.notices)
		}
		a.goBack()
		if a.path != ruleDetailsPath || a.ruleByTag("r2") == nil {
			t.Fatalf("Back went to %s", a.path)
		}
	})

	// The panel closing is still the end of the page: nothing is unlocked into a page
	// that the next open replaces, and what was written is put aside.
	t.Run("closed under Settings", func(t *testing.T) {
		a, f := newApp()
		f.err = errFake
		a.newRule()
		write(a)
		release := held(a)
		a.saveRule()
		a.openPage(settingsPath)
		(&shell{a: a}).stop()
		release()
		if a.ruleDraft == nil || a.ruleDraft.name != "Work" {
			t.Fatalf("what was written is lost: %+v", a.ruleDraft)
		}
		if !noticed(a, "Couldn't save the rule") {
			t.Fatalf("no word of the failure: %q", a.notices)
		}
	})
}
