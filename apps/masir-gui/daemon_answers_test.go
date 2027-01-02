package main

import (
	"context"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
)

// shortWaits makes a test of a daemon that doesn't answer short.
func shortWaits(t *testing.T) {
	t.Helper()
	read, action, every, retry, version := readLimit, actionLimit, answersEvery, answersRetry, versionLimit
	t.Cleanup(func() {
		readLimit, actionLimit, answersEvery, answersRetry, versionLimit = read, action, every, retry, version
	})
	readLimit, actionLimit, answersEvery, answersRetry, versionLimit =
		40*time.Millisecond, 40*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond
}

// waitingApp is an app whose panel is open on a daemon that waits at the gates it is given.
func waitingApp(t *testing.T, gates func(f *heldDaemon)) (*app, *heldDaemon, *mainLoop) {
	t.Helper()
	shortWaits(t)
	f := newHeldDaemon()
	f.fakeDaemon.status.Revision = 7
	a := newTestApp(f.fakeDaemon)
	gates(f)
	a.d = f
	l := runBeside(t, a)
	t.Cleanup(a.stopAnswers)
	return a, f, l
}

// A daemon that hangs says nothing on its stream, as one with nothing to say does.
func TestADaemonThatTakesNoRequestIsSaidToBeSilent(t *testing.T) {
	status, version := shut(), shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate, f.versionGate = status, version })
	tt := tester(a)
	height := a.restHeight()
	footer, _ := tt.Find("Masir v0.1.0")
	a.watchAnswers()
	l.until("a silent daemon", func() bool { return a.daemonState == daemonSilent })
	tt.Frame()
	for _, want := range []string{"Masir isn't responding", "This may be out of date"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	if now, _ := tt.Find("Masir v0.1.0"); a.restHeight() != height || now != footer || len(a.notices) != 0 {
		t.Errorf("the panel moved, or a toast came: height %v, was %v; %v", a.restHeight(), height, a.notices)
	}

	close(status.ch)
	close(version.ch)
	l.until("the daemon's return", func() bool { return a.daemonState == daemonAnswers })
	tt.Frame()
	if tt.HasText("Masir isn't responding") || !tt.HasText("Ready to connect") {
		t.Errorf("after its return: %q", tt.Texts())
	}
}

// Reads wait behind a change that takes long, and the daemon is fine.
func TestALongChangeReadsAsBusyNotSilent(t *testing.T) {
	status := shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate = status })
	tt := tester(a)
	a.watchAnswers()
	l.until("a busy daemon", func() bool {
		if a.daemonState == daemonSilent {
			t.Fatal("busy reads as silent")
		}
		return a.daemonState == daemonBusy
	})
	tt.Frame()
	if !tt.HasText("Masir is busy…") || tt.HasText("Masir isn't responding") {
		t.Errorf("texts = %q", tt.Texts())
	}
	a.lateChanges++ // the person's own change is what keeps it busy
	a.refreshUI()
	tt.Frame()
	if !tt.HasText(stillWorking) || tt.HasText("Masir is busy…") {
		t.Errorf("with a change of one's own: %q", tt.Texts())
	}
	a.lateChanges--
	close(status.ch)
	l.until("the end of the change", func() bool { return a.daemonState == daemonAnswers })
}

func TestNobodyAsksWhilePanelIsClosed(t *testing.T) {
	a, f, l := waitingApp(t, func(*heldDaemon) {})
	asked := make(chan struct{}, 1000)
	a.d = countingDaemon{f, asked}
	a.watchAnswers()
	l.until("a second question", func() bool { return len(asked) >= 2 })
	a.stopAnswers()
	l.idle(30 * time.Millisecond)
	before := len(asked)
	l.idle(80 * time.Millisecond)
	if len(asked) != before {
		t.Errorf("%d questions with the panel closed", len(asked)-before)
	}
}

type countingDaemon struct {
	*heldDaemon
	asked chan struct{}
}

func (f countingDaemon) GetStatus(ctx context.Context, r *pb.GetStatusRequest, o ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	f.asked <- struct{}{}
	return f.heldDaemon.GetStatus(ctx, r, o...)
}

// emptyPanel is the panel before its first list.
func emptyPanel(a *app) *ui.Tester {
	a.subscriptions.subscriptions, a.subscriptions.servers, a.subscriptions.byKey = nil, nil, nil
	a.rules.rules, a.rulesMetas = nil, nil
	a.listsLoaded, a.listsLoading, a.rulesLoaded = false, false, false
	a.refreshUI()
	return tester(a)
}

func TestListsBehindALongChangeWaitAndComeByThemselves(t *testing.T) {
	status, lists := shut(), shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate, f.listGate = status, lists })
	tt := emptyPanel(a)
	a.watchAnswers()
	a.refreshLists()
	first := a.listRefresh
	l.until("a third try", func() bool { return a.listRefresh >= first+2 })
	tt.Frame()
	if a.listsFailed || !a.listsLoading || tt.HasText("Couldn't load your servers") {
		t.Errorf("waiting behind a change reads as failed: %q", tt.Texts())
	}
	if !tt.HasText("Masir is busy…") || tt.HasText("No Servers Yet") || tt.HasText("NO RULES") {
		t.Errorf("texts = %q", tt.Texts())
	}
	close(status.ch)
	close(lists.ch)
	l.until("the servers", func() bool { return a.listsLoaded && a.daemonState == daemonAnswers })
	tt.Frame()
	if !tt.HasText(ltr("United Kingdom")) || tt.HasText("Masir is busy…") {
		t.Errorf("afterwards: %q", tt.Texts())
	}
}

func TestListsOfASilentDaemonFailAndComeBack(t *testing.T) {
	status, version, lists := shut(), shut(), shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate, f.versionGate, f.listGate = status, version, lists })
	tt := emptyPanel(a)
	a.watchAnswers()
	a.refreshLists()
	l.until("the failure", func() bool { return a.listsFailed })
	tt.Frame()
	for _, want := range []string{"Couldn't load your servers", "Try Again", "Masir isn't responding"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	close(status.ch)
	close(version.ch)
	close(lists.ch)
	// No status comes, as nothing changed: the daemon's first answer is the sign.
	l.until("the servers", func() bool { return a.listsLoaded && !a.listsFailed })
	tt.Frame()
	if !tt.HasText(ltr("United Kingdom")) {
		t.Errorf("afterwards: %q", tt.Texts())
	}
}

// The daemon lists servers during a change, and rules only after it.
func TestServersDoNotWaitForRulesBehindAChange(t *testing.T) {
	status, rules := shut(), shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate, f.rulesGate = status, rules })
	tt := emptyPanel(a)
	a.watchAnswers()
	a.refreshLists()
	l.until("the servers", func() bool { return a.listsLoaded })
	a.open = sectionRules
	a.refreshUI()
	tt.Frame()
	tt.Frame()
	if tt.HasText("No rules configured.") || !tt.HasText("Waiting for the rules") {
		t.Errorf("rules that haven't come: %q", tt.Texts())
	}
	close(status.ch)
	close(rules.ch)
	l.until("the rules", func() bool { return a.rulesLoaded && len(a.rules.rules) > 0 })
}

func TestListsAreNotReadAgainForAClosedPanel(t *testing.T) {
	lists := shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.listGate = lists })
	a.panelHidden = func() bool { return true }
	a.refreshLists()
	refresh := a.listRefresh
	l.until("the end of the read", func() bool { return !a.listsLoading })
	if a.listRefresh != refresh || a.refreshRev != 0 || a.daemonState != daemonAnswers {
		t.Errorf("refresh %d, was %d; revision %d; %v", a.listRefresh, refresh, a.refreshRev, a.daemonState)
	}
}

// The panel was closed while the lists waited, and opens again before the change is done.
func TestAnOpenDuringALongChangeDoesNotSayFailed(t *testing.T) {
	status, lists := shut(), shut()
	a, _, l := waitingApp(t, func(f *heldDaemon) { f.statusGate, f.listGate = status, lists })
	tt := emptyPanel(a)
	hidden := true
	a.panelHidden = func() bool { return hidden }
	a.refreshLists()
	l.until("the end of the read", func() bool { return a.listsFailed })
	hidden = false
	a.watchAnswers()
	l.until("a new read", func() bool { return a.daemonState == daemonBusy && a.listsLoading })
	tt.Frame()
	if tt.HasText("Couldn't load your servers") || !tt.HasText("Masir is busy…") {
		t.Errorf("texts = %q", tt.Texts())
	}
	close(status.ch)
	close(lists.ch)
	l.until("the servers", func() bool { return a.listsLoaded && !a.listsFailed })
}
