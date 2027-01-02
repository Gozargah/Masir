package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// slowChange is a change that the person makes, and how it shows while it isn't answered.
type slowChange struct {
	name  string
	begin func(a *app)
	shown func(a *app) bool // the change, which nothing takes back while the daemon works
	below string            // on its page, under where the page says that it is still working
}

var slowChanges = []slowChange{
	{"power", func(a *app) { a.setPower(true) }, func(a *app) bool { return a.switchOn() && a.busy == "Connecting…" }, "Masir v0.1.0"},
	{"server", func(a *app) { a.selectServer(a.subscriptions.servers[1]) }, func(a *app) bool {
		k, ok := a.activeKey()
		return ok && k.cfg == "c2"
	}, "Masir v0.1.0"},
	{"rule", func(a *app) {
		a.newRule()
		a.rulePage.name = "work"
		a.rulePage.values["port"] = "443"
		a.saveRule()
	}, func(a *app) bool { return a.rulePage.busy && a.path == ruleEditPath }, "Cancel"},
	{"setting", func(a *app) {
		a.openPage(settingsPath)
		a.setAlwaysOnProxy(true)
	}, func(a *app) bool { return a.alwaysOnProxy() }, "PORT NUMBER"},
}

func TestAChangeThatOutlivesTheLimitIsStillWorking(t *testing.T) {
	outcomes := []struct {
		name string
		err  error
		says string // in the notice or under what was refused; "" when nothing is
	}{
		{"applied", nil, ""},
		{"refused", errors.New("the daemon refused"), "Couldn't"},
		{"gone", status.Error(codes.Unavailable, "connection error: desc = socket closed"), "lost contact with the background service"},
	}
	for _, c := range slowChanges {
		for _, o := range outcomes {
			t.Run(c.name+"/"+o.name, func(t *testing.T) {
				f := newHeldDaemon()
				a := newTestApp(f.fakeDaemon)
				a.d = f
				late := make(chan func(), 4)
				changeLateAfter = func(d time.Duration, fn func()) {
					if d != limits.Action {
						t.Errorf("says so after %v, want %v", d, limits.Action)
					}
					late <- fn
				}
				l := runBeside(t, a)
				c.begin(a)
				tt := tester(a)
				var ctx context.Context
				l.until("the call", func() bool {
					select {
					case ctx = <-f.came:
						return true
					default:
						return false
					}
				})
				if _, ok := ctx.Deadline(); ok {
					t.Error("the change has a deadline: the daemon would drop it while it waits")
				}
				if a.stillWorking() || tt.HasText(stillWorking) {
					t.Fatal("says so before the limit")
				}
				height := a.restHeight()
				place, ok := tt.Find(c.below)
				if !ok {
					t.Fatalf("no %q in %q", c.below, tt.Texts())
				}
				go (<-late)()
				l.until("still working", a.stillWorking)
				tt.Frame()
				if !tt.HasText(stillWorking) {
					t.Errorf("no %q in %q", stillWorking, tt.Texts())
				}
				if !c.shown(a) || len(a.notices) != 0 {
					t.Errorf("the change went back, or a notice came: %v", a.notices)
				}
				if now, _ := tt.Find(c.below); a.restHeight() != height || now != place {
					t.Errorf("the page moved: height %v, was %v; %q at %v, was at %v", a.restHeight(), height, c.below, now, place)
				}

				f.answers <- o.err
				l.until("the answer", func() bool { return !a.stillWorking() && (o.err == nil || !c.shown(a)) })
				tt.Frame()
				if tt.HasText(stillWorking) {
					t.Error("still says so after the answer")
				}
				said := a.rulePage.err
				for _, id := range a.notices {
					said += a.noticeByID[id].title + " " + a.noticeByID[id].hint
				}
				if o.says == "" && said != "" || o.says != "" && said == "" {
					t.Errorf("said %q, want %q", said, o.says)
				}
				if o.name == "gone" && !strings.Contains(said, o.says) {
					t.Errorf("said %q, want %q", said, o.says)
				}
			})
		}
	}
}

// A quick change posts nothing for the clock it never needed.
func TestAQuickChangeNeverSaysStillWorking(t *testing.T) {
	a := newTestApp(ukServers())
	var late []func()
	changeLateAfter = func(_ time.Duration, fn func()) { late = append(late, fn) }
	a.setAlwaysOnProxy(true)
	posts := 0
	post := a.post
	a.post = func(fn func()) { posts++; post(fn) }
	for _, fn := range late {
		fn()
	}
	if len(late) != 1 || posts != 0 || a.stillWorking() {
		t.Fatalf("%d clocks, %d posts, still working: %v", len(late), posts, a.stillWorking())
	}
}
