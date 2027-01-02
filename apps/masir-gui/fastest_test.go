package main

import (
	"context"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const fastestLabel = "Use the Fastest Server"

// steppedDaemon answers latency tests one result at a time, as the test sends them.
type steppedDaemon struct {
	*fakeDaemon
	mu      sync.Mutex
	streams []*steppedStream
	reasons []string
}

type steppedStream struct {
	grpc.ClientStream
	ctx     context.Context
	sub     string
	ids     []string
	results chan *pb.TestSubscriptionLatencyResponse
	end     chan error
}

func (d *steppedDaemon) TestSubscriptionLatency(ctx context.Context, r *pb.TestSubscriptionLatencyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.TestSubscriptionLatencyResponse], error) {
	s := &steppedStream{ctx: ctx, sub: r.SubscriptionId, ids: r.ConfigIds, results: make(chan *pb.TestSubscriptionLatencyResponse), end: make(chan error, 1)}
	d.mu.Lock()
	d.streams = append(d.streams, s)
	d.mu.Unlock()
	return s, nil
}

func (d *steppedDaemon) SelectConfig(ctx context.Context, r *pb.SelectConfigRequest, opts ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	d.mu.Lock()
	d.reasons = append(d.reasons, r.Reason)
	d.mu.Unlock()
	return d.fakeDaemon.SelectConfig(ctx, r, opts...)
}

func (s *steppedStream) Recv() (*pb.TestSubscriptionLatencyResponse, error) {
	select {
	case r := <-s.results:
		return r, nil
	case err := <-s.end:
		return nil, err
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

// fastestRig runs the app's background work on goroutines and its main-thread work on the
// test's, one step at a time.
type fastestRig struct {
	t       *testing.T
	a       *app
	d       *steppedDaemon
	posts   chan func()
	running atomic.Int64
}

func newFastestRig(t *testing.T, f *fakeDaemon) *fastestRig {
	t.Helper()
	r := &fastestRig{t: t, a: newTestApp(f), d: &steppedDaemon{fakeDaemon: f}, posts: make(chan func(), 1<<14)}
	r.a.d = r.d
	r.a.async = func(fn func()) {
		r.running.Add(1)
		go func() {
			defer r.running.Add(-1)
			fn()
		}()
	}
	r.a.post = func(fn func()) { r.posts <- fn }
	r.a.open = sectionServers
	r.a.refreshUI()
	return r
}

// until runs main-thread work until ok holds.
func (r *fastestRig) until(what string, ok func() bool) {
	r.t.Helper()
	deadline := time.After(5 * time.Second)
	for !ok() {
		select {
		case fn := <-r.posts:
			fn()
		case <-deadline:
			r.t.Fatalf("timed out waiting for %s", what)
		default:
			runtime.Gosched()
		}
	}
}

// idle runs everything that is left, and fails if a stream is still open.
func (r *fastestRig) idle() {
	r.t.Helper()
	r.until("background work to finish", func() bool { return r.running.Load() == 0 && len(r.posts) == 0 })
}

// stream is the newest test of a subscription.
func (r *fastestRig) stream(sub string) *steppedStream {
	r.t.Helper()
	var found *steppedStream
	r.until("a test of "+sub, func() bool {
		r.d.mu.Lock()
		defer r.d.mu.Unlock()
		for _, s := range slices.Backward(r.d.streams) {
			if s.sub == sub {
				found = s
				return true
			}
		}
		return false
	})
	return found
}

func (r *fastestRig) opened() int {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	return len(r.d.streams)
}

// answer delivers one result; zero milliseconds stand for a server that failed.
func (r *fastestRig) answer(s *steppedStream, cfg string, ms int64) {
	r.t.Helper()
	res := &pb.LatencyResult{LatencyMs: ms, TestedAtMs: time.Now().UnixMilli()}
	if ms == 0 {
		res.Error = "context deadline exceeded"
	}
	select {
	case s.results <- &pb.TestSubscriptionLatencyResponse{ConfigId: cfg, Result: res}:
	case <-time.After(5 * time.Second):
		r.t.Fatalf("nobody took the result of %s/%s", s.sub, cfg)
	}
	(<-r.posts)()
}

func (r *fastestRig) selections() []string {
	r.d.fakeDaemon.mu.Lock()
	defer r.d.fakeDaemon.mu.Unlock()
	var out []string
	for _, c := range r.d.calls {
		if len(c) > 7 && c[:7] == "select " {
			out = append(out, c[7:])
		}
	}
	return out
}

func (r *fastestRig) wantSelections(want ...string) {
	r.t.Helper()
	if got := r.selections(); !slices.Equal(got, want) {
		r.t.Fatalf("selected %v, want %v", got, want)
	}
}

func (r *fastestRig) wantNotices(want ...string) {
	r.t.Helper()
	if !slices.Equal(r.a.notices, want) {
		r.t.Fatalf("notices = %q, want %q", r.a.notices, want)
	}
}

func TestFastestTestsEveryServerAndSelectsTheWinner(t *testing.T) {
	r := newFastestRig(t, multiSubDaemon())
	tt := tester(r.a)
	r.a.serversList.ScrollToEnd()
	tt.Advance(time.Second)
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	for sub, ids := range map[string][]string{"s1": {"c1", "c2"}, "s2": {"c3", "c4"}, "s3": {"c5", "c6"}} {
		s := r.stream(sub)
		if !slices.Equal(s.ids, ids) {
			t.Fatalf("%s tests %v, want %v", sub, s.ids, ids)
		}
		if _, limited := s.ctx.Deadline(); limited {
			t.Fatal("a long list would be cut short, unlike masir use --fastest")
		}
	}
	r.answer(r.stream("s1"), "c1", 90)
	r.answer(r.stream("s2"), "c4", 40)
	r.answer(r.stream("s3"), "c5", 40) // a tie goes to the one that answered first
	r.answer(r.stream("s1"), "c2", 300)
	r.answer(r.stream("s3"), "c6", 41)
	r.wantSelections()
	r.answer(r.stream("s2"), "c3", 55)
	r.idle()
	r.wantSelections("s2/c4")
	if !slices.Equal(r.d.reasons, []string{"fastest"}) {
		t.Fatalf("reasons = %v", r.d.reasons)
	}
	if r.opened() != 3 {
		t.Fatalf("%d streams, want one per subscription", r.opened())
	}
	// What follows a click on a row follows this too: the list folds away and the main
	// row shows the choice, so there is nothing for a toast to add.
	if key, _ := r.a.activeKey(); key != (serverKey{"s2", "c4"}) || r.a.open != sectionNone {
		t.Fatalf("active = %v, open = %v", key, r.a.open)
	}
	r.wantNotices()
	if len(r.a.testing) != 0 || r.a.fastest != nil {
		t.Fatalf("testing = %v, fastest = %v", r.a.testing, r.a.fastest)
	}
}

func TestFastestShowsProgressAndStops(t *testing.T) {
	r := newFastestRig(t, ukServers())
	tt := tester(r.a)
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	old := r.stream("s1")
	tt.Frame()
	if !tt.HasText("Tested 0 of 2") || len(r.a.testing) != 2 {
		t.Fatalf("no progress: testing = %v, texts = %v", r.a.testing, tt.Texts())
	}
	r.answer(old, "c2", 42)
	tt.Frame()
	if !tt.HasText("Tested 1 of 2") {
		t.Fatalf("progress did not advance: %v", tt.Texts())
	}
	if err := tt.Click("Stop testing"); err != nil {
		t.Fatal(err)
	}
	if old.ctx.Err() == nil || len(r.a.testing) != 0 {
		t.Fatalf("still testing %v, stream: %v", r.a.testing, old.ctx.Err())
	}
	tt.Frame()
	if tt.HasText("Tested 1 of 2") {
		t.Fatal("the progress stayed after Stop")
	}

	// A new search before the old stream has wound down tests every server again, and
	// the old stream's end can't take a row from it.
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	r.until("the second test", func() bool { return r.opened() == 2 })
	r.until("the first test to end", func() bool { return r.running.Load() == 1 && len(r.posts) == 0 })
	if s := r.stream("s1"); !slices.Equal(s.ids, []string{"c1", "c2"}) || len(r.a.testing) != 2 {
		t.Fatalf("the second search tests %v; testing = %v", s.ids, r.a.testing)
	}
	r.a.stopFastest()
	r.idle()
	r.wantSelections()
	r.wantNotices()
}

func TestFastestChoosesAmongTheServersThatAnswered(t *testing.T) {
	r := newFastestRig(t, multiSubDaemon())
	r.a.useFastest()
	r.answer(r.stream("s1"), "c1", 0)
	r.answer(r.stream("s1"), "c2", 120)
	r.answer(r.stream("s2"), "c3", 0)
	r.answer(r.stream("s2"), "c4", 80)
	r.stream("s3").end <- errors.New("the daemon could not test it")
	r.idle()
	r.wantSelections("s2/c4")
	r.wantNotices()
}

// How a search ended without switching shows where it ran, not in a toast over it.
func TestFastestSaysInItsAreaWhyNothingChanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(r *fastestRig, s *steppedStream)
		want string
	}{
		{"no server answered", func(r *fastestRig, s *steppedStream) {
			r.answer(s, "c1", 0)
			r.answer(s, "c2", 0)
		}, "No server responded"},
		{"the daemon refused", func(r *fastestRig, s *steppedStream) {
			s.end <- errors.New("the daemon could not test it")
		}, "Couldn't test the servers. Try again in a moment."},
		{"the fastest is in use", func(r *fastestRig, s *steppedStream) {
			r.answer(s, "c1", 30)
			r.answer(s, "c2", 60)
		}, "The fastest server is already selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFastestRig(t, ukServers())
			tt := tester(r.a)
			tt.UseScreenReader()
			if err := tt.Click(fastestLabel); err != nil {
				t.Fatal(err)
			}
			tc.end(r, r.stream("s1"))
			r.idle()
			tt.Frame()
			r.wantSelections()
			r.wantNotices()
			if !tt.HasText(tc.want) || !tt.HasText(fastestLabel) || r.a.open != sectionServers {
				t.Fatalf("texts = %v, open = %v", tt.Texts(), r.a.open)
			}
			tt.Advance(time.Second) // a screen reader gets the tree at its own pace
			if said := tt.Announcements(); !slices.Contains(said, tc.want) {
				t.Fatalf("announced %q", said)
			}
			// The next search starts with a clean line.
			if err := tt.Click(fastestLabel); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if tt.HasText(tc.want) {
				t.Fatal("the last search's outcome stayed over the new one")
			}
			r.a.stopFastest()
			r.idle()
		})
	}
}

// The outcome doesn't wait in the area for another day.
func TestFastestOutcomeGoesWithTheList(t *testing.T) {
	for name, do := range map[string]func(*app){
		"the list closed":     func(a *app) { a.toggle(sectionServers) },
		"another page opened": func(a *app) { a.openPage(settingsPath) },
		"the power changed":   func(a *app) { a.async = func(func()) {}; a.setPower(true) },
		"a server was chosen elsewhere": func(a *app) {
			st := proto.Clone(a.status).(*pb.Status)
			st.ActiveConfigId = "c2"
			a.applyStatus(st)
		},
		"another test started": func(a *app) { a.async = func(func()) {}; a.testServers() },
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.open = sectionServers
			a.fastestNote = fastestNote{title: "No server responded", problem: true, active: a.chosenServer()}
			a.applyStatus(statusWithTraffic(a, 7))
			if a.fastestNote.title == "" {
				t.Fatal("a status update took it away")
			}
			do(a)
			if a.fastestNote != (fastestNote{}) {
				t.Fatalf("still says %q", a.fastestNote.text())
			}
		})
	}
}

// A reason that takes more than a line is not cut off by the end of the list.
func TestFastestShowsAllOfALongReason(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	r := newFastestRig(t, f)
	tt := tester(r.a)
	r.a.serversList.ScrollToEnd()
	tt.Advance(time.Second)
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	r.stream("s1").end <- status.Error(codes.PermissionDenied, "refused")
	r.idle()
	tt.Advance(time.Second)
	text, ok := tt.Find("Couldn't test the servers. Permission denied. Check your access and try again.")
	list := r.a.serversList.list.Bounds()
	if !ok || text.H < 2*fastestLineHeight || text.Y+text.H > list.Y+list.H {
		t.Fatalf("reason at %v (%v) in the list at %v", text, ok, list)
	}
}

// The line under the button is the last to scroll into view. An outcome that lands while
// only the button shows brings its line along, as no toast repeats it.
func TestFastestShowsTheOutcomeOfAHalfVisibleArea(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	r := newFastestRig(t, f)
	tt := tester(r.a)
	r.a.serversList.ScrollToEnd()
	tt.Advance(time.Second)
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	s := r.stream("s1")
	list := r.a.serversList.list.Bounds()
	tt.Scroll(ui.Point{X: list.X + 20, Y: list.Y + 60}, 0, -(fastestAreaPad + fastestAreaGap + fastestLineHeight))
	tt.Advance(time.Second)
	if line, ok := tt.Find("Tests every server, so it can take a while"); !ok || line.Y < list.Y+list.H {
		t.Fatalf("the line at %v (%v) isn't just under the list at %v", line, ok, list)
	}
	s.end <- io.EOF
	r.idle()
	tt.Advance(time.Second)
	if line, ok := tt.Find("No server responded"); !ok || line.Y+line.H > list.Y+list.H {
		t.Fatalf("the outcome is at %v (%v) in the list at %v; notices = %q", line, ok, list, r.a.notices)
	}
	r.wantNotices()
}

// Without the area on screen a toast says it, once for all the subscriptions.
func TestFastestTellsAPersonWhoScrolledAway(t *testing.T) {
	f := multiSubDaemon()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	r := newFastestRig(t, f)
	tt := tester(r.a)
	r.a.useFastest()
	tt.Frame()
	for _, sub := range []string{"s1", "s2", "s3"} {
		r.stream(sub).end <- errors.New("the daemon could not test it")
	}
	r.idle()
	r.wantSelections()
	if len(r.a.notices) != 1 || r.a.noticeByID[r.a.notices[0]].title != "Couldn't test the servers" {
		t.Fatalf("notices = %q", r.a.notices)
	}
	if r.a.fastestNote != (fastestNote{}) {
		t.Fatal("said twice")
	}
}

func TestFastestWaitsForTestsAlreadyRunning(t *testing.T) {
	r := newFastestRig(t, ukServers())
	r.a.testServers(server{key: serverKey{"s1", "c2"}})
	running := r.stream("s1")
	r.a.useFastest()
	r.until("the search's own test", func() bool { return r.opened() == 2 })
	own := r.stream("s1")
	if !slices.Equal(own.ids, []string{"c1"}) {
		t.Fatalf("the search tests %v, want only the idle server", own.ids)
	}
	r.answer(own, "c1", 90)
	r.wantSelections()
	r.answer(running, "c2", 20)
	running.end <- io.EOF
	r.idle()
	r.wantSelections("s1/c2")

	// Stopping leaves a test the search didn't start alone.
	r = newFastestRig(t, ukServers())
	r.a.testServers(server{key: serverKey{"s1", "c2"}})
	running = r.stream("s1")
	r.a.useFastest()
	r.a.stopFastest()
	if running.ctx.Err() != nil || len(r.a.testing) != 1 || !r.a.testing[serverKey{"s1", "c2"}] {
		t.Fatalf("testing = %v, stream: %v", r.a.testing, running.ctx.Err())
	}
	running.end <- io.EOF
	r.idle()
}

// A test the search only waited for can fail, or give up while the daemon is busy with other
// servers. The search then tests what is left itself, so it still compares every server.
func TestFastestTakesOverATestThatEndsEarly(t *testing.T) {
	start := func() *fastestRig {
		r := newFastestRig(t, ukServers())
		r.a.testServers()
		borrowed := r.stream("s1")
		r.a.useFastest()
		r.answer(borrowed, "c1", 80)
		if r.opened() != 1 {
			t.Fatal("the search tests servers that were under test already")
		}
		borrowed.end <- context.DeadlineExceeded
		r.until("the search's own test", func() bool { return r.opened() == 2 })
		if own := r.stream("s1"); !slices.Equal(own.ids, []string{"c2"}) || !r.a.testing[serverKey{"s1", "c2"}] {
			t.Fatalf("the search tests %v; testing = %v", own.ids, r.a.testing)
		}
		r.wantSelections()
		r.wantNotices() // nothing was lost
		return r
	}

	r := start()
	r.answer(r.stream("s1"), "c2", 20)
	r.idle()
	r.wantSelections("s1/c2")
	r.wantNotices()

	r = start()
	own := r.stream("s1")
	r.a.stopFastest()
	if own.ctx.Err() == nil || len(r.a.testing) != 0 {
		t.Fatalf("Stop left the test it took over: testing = %v", r.a.testing)
	}
	r.idle()

	// One that can't be tested at all is told once, with the reason, where the search ran.
	r = newFastestRig(t, ukServers())
	tt := tester(r.a)
	r.a.testServers()
	r.a.useFastest()
	tt.Frame()
	r.stream("s1").end <- errors.New("the daemon could not test it")
	r.until("the search's own test", func() bool { return r.opened() == 2 })
	r.stream("s1").end <- errors.New("the daemon could not test it")
	r.idle()
	tt.Frame()
	if !tt.HasText("Couldn't test the servers. Try again in a moment.") {
		t.Fatalf("texts = %v", tt.Texts())
	}
	r.wantNotices()
	r.wantSelections()
}

// Whatever the person does about the connection while the test runs is the last word.
func TestFastestNeverSwitchesUnderThePerson(t *testing.T) {
	pending := func(a *app) { a.async = func(func()) {} } // the daemon hasn't answered yet
	status := func(a *app, change func(*pb.Status)) {
		st := proto.Clone(a.status).(*pb.Status)
		change(st)
		a.applyStatus(st)
	}
	for _, tc := range []struct {
		name string
		on   bool
		do   func(a *app)
		want []string
	}{
		{name: "selects a server", do: func(a *app) { a.selectServer(a.subscriptions.byKey[serverKey{"s1", "c2"}]) }, want: []string{"s1/c2"}},
		{name: "selects the same server again", do: func(a *app) { a.selectServer(a.subscriptions.byKey[serverKey{"s1", "c1"}]) }, want: []string{"s1/c1"}},
		{name: "opens another page", do: func(a *app) { a.openPage(settingsPath) }},
		{name: "folds the list", do: func(a *app) { a.toggle(sectionServers) }},
		{name: "opens the rules", do: func(a *app) { a.toggle(sectionRules) }},
		{name: "closes the panel", do: func(a *app) { (&shell{a: a}).stop() }},
		{name: "turns masir off", on: true, do: func(a *app) { pending(a); a.setPower(false) }},
		{name: "turns masir on", do: func(a *app) { pending(a); a.setPower(true) }},
		{name: "turns masir off elsewhere", on: true, do: func(a *app) {
			status(a, func(st *pb.Status) { st.Settings.Power = false })
		}},
		{name: "selects a server elsewhere", do: func(a *app) {
			status(a, func(st *pb.Status) { st.ActiveSubscriptionId, st.ActiveConfigId = "s3", "c5" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := multiSubDaemon()
			f.status.Settings.Power = tc.on
			r := newFastestRig(t, f)
			r.a.useFastest()
			r.answer(r.stream("s2"), "c4", 10)
			for _, sub := range []string{"s1", "s2", "s3"} {
				r.stream(sub)
			}
			tc.do(r.a)
			if r.a.fastest != nil || len(r.a.testing) != 0 {
				t.Fatalf("the search goes on: testing = %v", r.a.testing)
			}
			r.idle() // every stream was cancelled, or this would wait for it
			r.wantSelections(tc.want...)
			r.wantNotices()
		})
	}
}

func TestFastestGivesWayToAnotherTest(t *testing.T) {
	r := newFastestRig(t, multiSubDaemon())
	r.a.useFastest()
	s1, s2, s3 := r.stream("s1"), r.stream("s2"), r.stream("s3")
	r.a.testServers(server{key: serverKey{"s1", "c1"}}) // being tested: nothing starts
	if r.a.fastest == nil {
		t.Fatal("a click on a row under test ended the search")
	}
	r.answer(s1, "c1", 10)
	r.a.testServers(server{key: serverKey{"s1", "c1"}})
	if r.a.fastest != nil {
		t.Fatal("the search goes on beside the person's own test")
	}
	r.until("their test", func() bool { return r.opened() == 4 })
	again := r.stream("s1")
	// The rows under test finish as a plain test does, and nothing is selected.
	r.answer(s1, "c2", 20)
	r.answer(s2, "c3", 30)
	r.answer(s2, "c4", 40)
	r.answer(s3, "c5", 50)
	r.answer(s3, "c6", 60)
	r.answer(again, "c1", 15)
	for _, s := range []*steppedStream{s1, s2, s3, again} {
		s.end <- io.EOF
	}
	r.idle()
	r.wantSelections()
	r.wantNotices()
	if len(r.a.testing) != 0 || r.a.latency[serverKey{"s3", "c6"}] != 60 {
		t.Fatalf("testing = %v, latency = %v", r.a.testing, r.a.latency)
	}
}

// What the app does by itself is not a reason to give up.
func TestFastestOutlivesBackgroundUpdates(t *testing.T) {
	f := ukServers()
	f.status.Settings.Power = true
	r := newFastestRig(t, f)
	r.a.useFastest()
	s := r.stream("s1")
	r.answer(s, "c1", 90)
	r.a.refreshActiveLatency(context.Background())
	r.until("the background test", func() bool { return r.opened() == 2 })
	r.a.applyStatus(statusWithTraffic(r.a, 7))
	r.a.refreshLists()
	if r.a.fastest == nil {
		t.Fatal("a background update ended the search")
	}
	background := r.stream("s1")
	background.end <- io.EOF
	r.answer(s, "c2", 20)
	r.idle()
	r.wantSelections("s1/c2")
}

// A search has no limit on all of it, but ends as a plain test does once nothing has answered
// for a while: with the fastest of those that did, or with the reason where it ran.
func TestFastestEndsWhenTheDaemonFallsSilent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer bool
	}{{"nothing answered", false}, {"one server answered", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := ukServers()
				a := newTestApp(f)
				d := &silentAfterDaemon{fakeDaemon: f}
				if tc.answer {
					d.first = "c2"
				}
				a.d = d
				a.open = sectionServers
				a.refreshUI()
				tt := tester(a)
				start := time.Now()
				if err := tt.Click(fastestLabel); err != nil { // the fakes run it to its end
					t.Fatal(err)
				}
				if took := time.Since(start); took != latencyIdleLimit {
					t.Fatalf("ended after %v", took)
				}
				tt.Frame()
				if a.fastest != nil || len(a.testing) != 0 || len(a.notices) != 0 {
					t.Fatalf("fastest = %v, testing = %v, notices = %q", a.fastest, a.testing, a.notices)
				}
				const why = "Couldn't test the servers. The request timed out. Try again."
				if tt.HasText(why) == tc.answer || f.called("select s1/c2") != tc.answer {
					t.Fatalf("calls = %v, texts = %v", f.calls, tt.Texts())
				}
			})
		})
	}
}

// silentAfterDaemon answers for one server, if it is given, and then never again.
type silentAfterDaemon struct {
	*fakeDaemon
	first string
}

func (d *silentAfterDaemon) TestSubscriptionLatency(ctx context.Context, _ *pb.TestSubscriptionLatencyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.TestSubscriptionLatencyResponse], error) {
	return &silentAfterStream{ctx: ctx, first: d.first}, nil
}

type silentAfterStream struct {
	grpc.ClientStream
	ctx   context.Context
	first string
}

func (s *silentAfterStream) Recv() (*pb.TestSubscriptionLatencyResponse, error) {
	if id := s.first; id != "" {
		s.first = ""
		return &pb.TestSubscriptionLatencyResponse{ConfigId: id, Result: &pb.LatencyResult{LatencyMs: 40, TestedAtMs: 2}}, nil
	}
	<-s.ctx.Done()
	return nil, status.FromContextError(s.ctx.Err()).Err()
}

// The daemon takes tests in turn, so a search started behind a long one hears nothing from
// its own probes for minutes. The results it waits for with them show it is moving.
func TestFastestOutlastsATestItWaitsBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := multiSubDaemon()
		f.configs["s1"] = manyConfigs(20)
		a := newTestApp(f)
		a.d = &slowLatencyDaemon{fakeDaemon: f, every: 16 * time.Second, answers: map[string]int{"s1": 20}}
		var mu sync.Mutex
		a.post = func(fn func()) { mu.Lock(); defer mu.Unlock(); fn() }
		var wg sync.WaitGroup
		a.async = func(fn func()) { wg.Go(fn) }
		var long []server
		for _, s := range a.subscriptions.servers {
			if s.key.sub == "s1" {
				long = append(long, s)
			}
		}
		mu.Lock()
		a.testServers(long...)
		a.useFastest()
		p := a.fastest
		mu.Unlock()
		time.Sleep(19 * 16 * time.Second)
		synctest.Wait()
		mu.Lock()
		if a.fastest != p || p.err != nil || len(p.waiting) != 5 {
			t.Errorf("the search was cut short: %s, %v", p.progress(), p.err)
		}
		mu.Unlock()
		wg.Wait()
		if a.fastest != nil || len(a.testing) != 0 {
			t.Fatalf("still testing %v", a.testing)
		}
	})
}

// The list has folded over the choice by the time the daemon refuses it, so this is told as
// for a row the person clicked: once, and not at all when they have chosen another since.
func TestFastestReportsARefusedSelection(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		f := ukServers()
		f.failSelect = errFake
		r := newFastestRig(t, f)
		tt := tester(r.a)
		r.a.useFastest()
		s := r.stream("s1")
		r.answer(s, "c1", 90)
		release := func() {}
		if replaced {
			release = held(r.a)
		}
		r.answer(s, "c2", 20)
		if replaced {
			r.a.pend.active.set(serverKey{"s1", "c1"}) // a newer choice, still on its way
		}
		release()
		r.idle()
		tt.Advance(time.Second)
		r.wantSelections("s1/c2")
		if !slices.Equal(r.d.reasons, []string{"fastest"}) {
			t.Fatalf("reasons = %v", r.d.reasons)
		}
		if key, _ := r.a.activeKey(); key != (serverKey{"s1", "c1"}) || r.a.fastestNote != (fastestNote{}) {
			t.Fatalf("active = %v, note = %q", key, r.a.fastestNote.text())
		}
		if replaced {
			r.wantNotices()
		} else if len(r.a.notices) != 1 || r.a.noticeByID[r.a.notices[0]].title != "Couldn't select that server" {
			t.Fatalf("notices = %q", r.a.notices)
		}
	}
}

// Servers that haven't arrived are not too few to choose from, and there is nothing to test
// yet: no button shows for them, whether they are awaited or couldn't be loaded.
func TestFastestWaitsForTheServerList(t *testing.T) {
	for name, tc := range map[string]struct {
		failed bool
		text   string
	}{
		"loading": {false, serversAwaited},
		"failed":  {true, "Couldn't load your servers"},
	} {
		t.Run(name, func(t *testing.T) {
			f := ukServers()
			a := newTestApp(f)
			a.listsLoaded, a.subscriptions = false, subscriptionStore{}
			a.serverRowsRev++
			a.open = sectionServers
			release := held(a)
			a.refreshLists()
			if tc.failed {
				f.failLists = errFake
				release()
			}
			tt := tester(a)
			tt.Advance(time.Second)
			if _, ok := tt.Find(fastestLabel); ok || !tt.HasText(tc.text) {
				t.Fatalf("without a list: %q", tt.Texts())
			}
			f.failLists = nil
			a.refreshLists()
			release()
			if tc.failed {
				// The notice took the card's place, and the open list went with its card.
				if a.open != sectionNone {
					t.Fatalf("the list marked open without its card is %v", a.open)
				}
				a.toggle(sectionServers)
			}
			tt.Advance(time.Second)
			if _, ok := tt.Find(fastestLabel); !ok || tt.HasText(tc.text) {
				t.Fatalf("once loaded: %q", tt.Texts())
			}
		})
	}
}

// A refresh that fails keeps the servers and a search among them. One that brings an empty
// list replaces the whole card, so the search ends with its servers.
func TestFastestWhenARefreshBringsNoServers(t *testing.T) {
	r := newFastestRig(t, ukServers())
	tt := tester(r.a)
	r.a.useFastest()
	s := r.stream("s1")
	r.d.failLists = errFake
	r.a.refreshLists()
	r.until("the failed refresh", func() bool { return r.a.listsFailed })
	tt.Frame()
	if _, ok := tt.Find("Stop testing"); !ok || r.a.fastest == nil {
		t.Fatalf("a failed refresh took the search away: %q", tt.Texts())
	}

	r.d.failLists = nil
	r.d.subs, r.d.configs = nil, nil
	r.a.refreshLists()
	r.until("the empty list", func() bool { return len(r.a.subscriptions.servers) == 0 })
	tt.Frame()
	if r.a.fastest != nil || len(r.a.testing) != 0 || s.ctx.Err() == nil || !tt.HasText("No Servers Yet") {
		t.Fatalf("the search goes on without a Stop: testing = %v, texts = %q", r.a.testing, tt.Texts())
	}
	r.idle()
	r.wantSelections()
	r.wantNotices()
}

func TestFastestSkipsAServerARefreshTookAway(t *testing.T) {
	f := multiSubDaemon()
	r := newFastestRig(t, f)
	r.a.useFastest()
	r.answer(r.stream("s2"), "c3", 10)
	r.answer(r.stream("s2"), "c4", 30)
	r.answer(r.stream("s1"), "c1", 90)
	r.answer(r.stream("s1"), "c2", 50)
	r.answer(r.stream("s3"), "c5", 70)
	delete(r.a.subscriptions.byKey, serverKey{"s2", "c3"})
	r.a.latencyGen[serverKey{"s2", "c4"}]++ // the same id, with other settings
	r.answer(r.stream("s3"), "c6", 60)
	r.idle()
	r.wantSelections("s1/c2")
}

// A server that was gone for a moment can come back with other settings under the same id. What
// was measured before says nothing about it.
func TestFastestForgetsAServerThatLeft(t *testing.T) {
	f := ukServers()
	r := newFastestRig(t, f)
	england, germany := f.configs["s1"][0], f.configs["s1"][1]
	germany.ContentId = "v1"
	refresh := func(configs ...*pb.SubscriptionConfig) {
		f.configs["s1"] = configs
		r.a.refreshLists()
		r.until("the refresh", func() bool { return !r.a.listsLoading })
	}
	refresh(england, germany)
	r.a.useFastest()
	s := r.stream("s1")
	r.answer(s, "c2", 20)
	refresh(england)
	changed := proto.Clone(germany).(*pb.SubscriptionConfig)
	changed.ContentId, changed.Latency = "v2", nil // the daemon keeps no number for new settings
	refresh(england, changed)
	if ms, ok := r.a.latency[serverKey{"s1", "c2"}]; ok {
		t.Fatalf("the row shows %d ms, measured with other settings", ms)
	}
	r.answer(s, "c1", 90)
	r.idle()
	r.wantSelections()
	if want := "The fastest server is already selected"; r.a.fastestNote.title != want && !hasNotice(r.a, want) {
		t.Fatalf("note = %q, notices = %q", r.a.fastestNote.text(), r.a.notices)
	}
}

// An answer the daemon saved but couldn't deliver counts, unless it is older than the test:
// then it is from a search that was stopped, not from this one.
func TestFastestCountsOnlyItsOwnSavedAnswers(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want []string
	}{{"from this test", -time.Second, []string{"s1/c2"}}, {"from an earlier one", time.Minute, nil}} {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			r := newFastestRig(t, f)
			r.a.useFastest()
			s := r.stream("s1")
			r.answer(s, "c1", 90)
			f.configs["s1"][1].Latency = &pb.LatencyResult{LatencyMs: 20, TestedAtMs: time.Now().Add(-tc.age).UnixMilli()}
			s.end <- io.EOF
			r.idle()
			r.wantSelections(tc.want...)
			if r.a.latency[serverKey{"s1", "c2"}] != 20 {
				t.Fatal("the row doesn't show the saved result")
			}
		})
	}
}

// A search is a test the person started: its first answers wait for its end however long the
// person is away, and what it measured expires after it like the results of any other test.
func TestFastestAndTheLatencyExpiry(t *testing.T) {
	used, other := serverKey{"s1", "c1"}, serverKey{"s1", "c2"}
	for _, tc := range []struct {
		name string
		end  func(r *fastestRig, s *steppedStream)
		want []string
	}{
		{"it selects", func(r *fastestRig, s *steppedStream) { r.answer(s, "c1", 90) }, []string{"s1/c2"}},
		{"stopped", func(r *fastestRig, _ *steppedStream) { r.a.stopFastest() }, nil},
		{"given up", func(r *fastestRig, s *steppedStream) {
			r.a.releaseFastest()
			r.answer(s, "c1", 90)
			s.end <- io.EOF
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFastestRig(t, ukServers())
			c := newAwayClock(t)
			c.now = time.Now()
			r.a.useFastest()
			s := r.stream("s1")
			r.answer(s, "c2", 20)
			r.a.leaveLatency() // the window lost focus; the search goes on
			c.now = c.now.Add(2 * latencyKeep)
			c.fire()
			for len(r.posts) > 0 {
				(<-r.posts)()
			}
			if r.a.latency[other] != 20 || r.a.fastest == nil {
				t.Fatalf("a running search lost an answer: %v", r.a.latency)
			}
			tc.end(r, s)
			r.idle()
			r.wantSelections(tc.want...)
			if r.a.latencyTests != 0 {
				t.Fatalf("%d tests still count as running", r.a.latencyTests)
			}
			c.now = c.now.Add(latencyKeep)
			c.fire()
			r.idle()
			_, one := r.a.latency[used]
			_, two := r.a.latency[other]
			if one || two {
				t.Fatalf("results never expired: %v", r.a.latency)
			}
		})
	}
}

// Closing the panel ends a search, and its results have the usual time from then on.
func TestFastestResultsExpireAfterThePanelClosed(t *testing.T) {
	r := newFastestRig(t, ukServers())
	c := newAwayClock(t)
	c.now = time.Now()
	r.a.useFastest()
	r.answer(r.stream("s1"), "c2", 20)
	(&shell{a: r.a}).stop()
	r.idle()
	if r.a.fastest != nil || r.a.latency[serverKey{"s1", "c2"}] != 20 {
		t.Fatalf("fastest = %v, latency = %v", r.a.fastest, r.a.latency)
	}
	c.now = time.Now().Add(latencyKeep) // the results carry the real time
	c.fire()
	r.idle()
	if len(r.a.latency) != 0 {
		t.Fatalf("results never expired: %v", r.a.latency)
	}
	r.wantSelections()
}

// Other tests go on beside a long search: the app measures the server in use, and a refresh
// brings what the command line measured. The search goes by what the rows show at its end.
func TestFastestGoesByTheNewestResults(t *testing.T) {
	const already = "The fastest server is already selected"
	probed := func(ms int64) func(*fastestRig) { // the server in use, s1/c1, measured again
		return func(r *fastestRig) {
			r.a.refreshActiveLatency(context.Background())
			r.until("the background test", func() bool { return r.opened() == 2 })
			s := r.stream("s1")
			r.answer(s, "c1", ms)
			s.end <- io.EOF
			r.until("its end", func() bool { return r.running.Load() == 1 && len(r.posts) == 0 })
		}
	}
	refreshed := func(ms int64) func(*fastestRig) {
		return func(r *fastestRig) {
			key, configs := serverKey{"s1", "c1"}, slices.Clone(r.d.configs["s1"])
			configs[0] = proto.Clone(configs[0]).(*pb.SubscriptionConfig)
			newer := time.Now().Add(time.Second).UnixMilli()
			configs[0].Latency = &pb.LatencyResult{LatencyMs: ms, TestedAtMs: newer}
			r.d.configs["s1"] = configs
			r.a.refreshLists()
			r.until("the refresh", func() bool { return r.a.latencyAt[key] == newer })
		}
	}
	for _, tc := range []struct {
		name  string
		first int64 // what s1/c1 answers the search; s1/c2 takes 60 ms
		then  func(*fastestRig)
		row   int64
		want  []string
	}{
		{"it failed since", 20, probed(0), -1, []string{"s1/c2"}},
		{"it is slower now", 20, probed(90), 90, []string{"s1/c2"}},
		{"it is slower in a refresh", 20, refreshed(90), 90, []string{"s1/c2"}},
		{"it took as long again", 20, probed(20), 20, nil},
		{"a refresh brought the same number", 20, refreshed(20), 20, nil},
		{"it is faster now", 90, probed(20), 20, nil},
		{"it works now", 0, probed(20), 20, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			f.status.Settings.Power = true
			r := newFastestRig(t, f)
			r.a.useFastest()
			s := r.stream("s1")
			r.answer(s, "c1", tc.first)
			tc.then(r)
			if ms := r.a.latency[serverKey{"s1", "c1"}]; ms != tc.row {
				t.Fatalf("the row shows %d ms, want %d", ms, tc.row)
			}
			r.answer(s, "c2", 60)
			r.idle()
			r.wantSelections(tc.want...)
			if said := r.a.fastestNote.title == already || hasNotice(r.a, already); said != (tc.want == nil) {
				t.Fatalf("note = %q, notices = %q", r.a.fastestNote.text(), r.a.notices)
			}
		})
	}
}

// The line that says how a search ended speaks of numbers in the rows, and goes with them.
func TestFastestOutcomeExpiresWithTheResults(t *testing.T) {
	r := newFastestRig(t, ukServers())
	tt := tester(r.a)
	c := newAwayClock(t)
	c.now = time.Now()
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	s := r.stream("s1")
	r.a.leaveLatency()
	r.answer(s, "c1", 30)
	r.answer(s, "c2", 60)
	r.idle()
	tt.Frame()
	const outcome = "The fastest server is already selected"
	if !tt.HasText(outcome) {
		t.Fatalf("no outcome: %q", tt.Texts())
	}
	c.now = time.Now().Add(latencyKeep) // the results carry the real time
	c.fire()
	r.idle()
	tt.Frame()
	tt.Frame()
	if _, measured := tt.Find("Test latency"); measured || tt.HasText(outcome) || !tt.HasText(fastestLabel) {
		t.Fatalf("after the results expired: %q", tt.Texts())
	}
}

// Only a test nobody asked for can keep a search waiting while results expire, as when the
// computer sleeps through it. What is left then, the server in use at most, compares with
// nothing: the search selects nothing and says why, without blaming the servers.
func TestFastestSaysWhenItsResultsExpired(t *testing.T) {
	const old = "The results are too old now. Try again."
	for _, tc := range []struct {
		name          string
		inUse, other  int64 // what they answer; zero stands for a failure
		want          string
		problem, away bool
	}{
		{name: "the server in use answers", inUse: 90, other: 20, want: old},
		{name: "the server in use fails", inUse: 0, other: 20, want: old},
		{name: "the area is out of sight", inUse: 0, other: 20, want: old, away: true},
		{name: "no server ever answered", inUse: 0, other: 0, want: "No server responded", problem: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			f.status.Settings.Power = true
			r := newFastestRig(t, f)
			tt := tester(r.a)
			tt.Advance(time.Second)
			c := newAwayClock(t)
			c.now = time.Now()
			r.a.refreshActiveLatency(context.Background())
			quiet := r.stream("s1")
			r.a.useFastest()
			r.until("the search's own test", func() bool { return r.opened() == 2 })
			own := r.stream("s1")
			r.answer(own, "c2", tc.other)
			own.end <- io.EOF
			r.until("its end", func() bool { return r.a.latencyTests == 0 })
			r.a.leaveLatency()
			c.now = c.now.Add(8 * time.Hour)
			r.a.returnLatency()
			if _, ok := r.a.latency[serverKey{"s1", "c2"}]; ok {
				t.Fatal("the result didn't expire")
			}
			if tc.away {
				r.a.query = "Germany" // the filtered list has no area once the search is over
				r.a.refreshUI()
			}
			r.answer(quiet, "c1", tc.inUse)
			quiet.end <- io.EOF
			r.idle()
			tt.Advance(time.Second)
			r.wantSelections()
			if tc.away {
				r.wantNotices(old)
				if n := r.a.noticeByID[r.a.notices[0]]; !n.routine() {
					t.Fatalf("it is told as an error: %+v", n)
				}
				return
			}
			r.wantNotices()
			line, ok := tt.Find(tc.want)
			if !ok || line.H != fastestLineHeight || r.a.fastestNote.problem != tc.problem {
				t.Fatalf("line at %v (%v), note = %+v, texts = %q", line, ok, r.a.fastestNote, tt.Texts())
			}
		})
	}
}

// A server that left and returned stays without a number that had expired before.
func TestLatencyOfAReturningServerStaysExpired(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	c := newAwayClock(t)
	key := serverKey{"s1", "c2"}
	server := f.configs["s1"][1]
	server.Latency = &pb.LatencyResult{LatencyMs: 80, TestedAtMs: c.now.UnixMilli()}
	a.refreshLists()
	if a.latency[key] != 80 {
		t.Fatalf("latency = %v", a.latency)
	}
	a.expireLatency(c.now)
	f.configs["s1"] = f.configs["s1"][:1]
	a.refreshLists()
	f.configs["s1"] = append(f.configs["s1"][:1:1], server)
	a.refreshLists()
	if ms, ok := a.latency[key]; ok {
		t.Fatalf("%d ms came back", ms)
	}
	server = proto.Clone(server).(*pb.SubscriptionConfig)
	server.Latency.TestedAtMs++
	f.configs["s1"] = append(f.configs["s1"][:1:1], server)
	a.refreshLists()
	if a.latency[key] != 80 {
		t.Fatal("a newer result didn't show")
	}
}

// The button is the last thing in the list, once, and beside no latency test.
func TestFastestAreaEndsTheServerList(t *testing.T) {
	f := multiSubDaemon()
	a := newTestApp(f)
	a.favourites = map[string]bool{"s1/c2": true, "s3/c5": true}
	a.favouritesRev++
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	check := func(when string) {
		t.Helper()
		a.serversList.ScrollToEnd()
		tt.Frame()
		tt.Advance(time.Second)
		button, ok := tt.Find(fastestLabel)
		if !ok {
			t.Fatalf("%s: no button: %v", when, tt.Texts())
		}
		var buttons, lists int
		for _, n := range tt.AccessAll() {
			if strings.Contains(strings.ToLower(n.Name), "use the fastest") {
				buttons++
			}
			if n.Name == "Fastest server" {
				lists++
			}
		}
		if buttons != 1 || lists != 1 {
			t.Fatalf("%s: %d buttons in %d rows", when, buttons, lists)
		}
		last := a.serverItems[len(a.serverItems)-1]
		name := "Test all US Fast configs"
		if last.group == nil {
			name = "Use " + last.srv.cfg.GetName()
		}
		if above, ok := tt.Find(name); !ok || above.Y+above.H > button.Y {
			t.Fatalf("%s: the button at %v isn't under the last row at %v", when, button, above)
		}
		seen := map[any]bool{}
		for i := range len(a.serverItems) + 1 {
			key := a.serversList.Key(i)
			if key == nil || seen[key] {
				t.Fatalf("%s: row %d has the key %v", when, i, key)
			}
			seen[key] = true
		}
		if a.serversList.Header(len(a.serverItems)) {
			t.Fatalf("%s: the area is a section header", when)
		}
	}
	check("open groups")
	a.toggleGroupCollapse("s3")
	a.refreshUI()
	check("last group folded")
	for _, id := range []string{favouritesGroupID, "s1", "s2"} {
		a.toggleGroupCollapse(id)
	}
	a.refreshUI()
	check("every group folded")
}

// It fills the list's width, and nothing under or over it moves as a search starts.
func TestFastestAreaKeepsItsSize(t *testing.T) {
	r := newFastestRig(t, ukServers())
	tt := tester(r.a)
	tt.Advance(time.Second)
	area := func() (ui.Rect, float32) {
		t.Helper()
		row, ok := tt.AccessNamed("Fastest server")
		if !ok {
			t.Fatal("no area")
		}
		return row.Bounds, r.a.mainHeight
	}
	idle, panel := area()
	button, _ := tt.Find(fastestLabel)
	list := r.a.serversList.list.Bounds()
	if abs32(idle.H-fastestAreaHeight) > 0.5 {
		t.Fatalf("the area is %v high, want %v", idle.H, fastestAreaHeight)
	}
	if left, right := button.X-list.X, list.X+list.W-button.X-button.W; abs32(left-fastestAreaPad) > 0.5 || abs32(right-fastestAreaPad) > 0.5 {
		t.Fatalf("the button leaves %v and %v beside it in the list, want %v", left, right, fastestAreaPad)
	}
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if running, h := area(); running != idle || h != panel {
		t.Fatalf("running: area %v, panel %v; idle: area %v, panel %v", running, h, idle, panel)
	}
	r.answer(r.stream("s1"), "c1", 0)
	r.answer(r.stream("s1"), "c2", 0)
	r.idle()
	tt.Advance(time.Second)
	if ended, h := area(); ended != idle || h != panel {
		t.Fatalf("ended: area %v, panel %v; idle: area %v, panel %v", ended, h, idle, panel)
	}
}

func TestFastestAreaNeedsAChoiceOfServers(t *testing.T) {
	for n := range 3 {
		f := ukServers()
		f.configs["s1"] = f.configs["s1"][:n]
		a := newTestApp(f)
		a.open = sectionServers
		a.refreshUI()
		tt := tester(a)
		if _, ok := tt.Find(fastestLabel); ok != (n > 1) {
			t.Fatalf("with %d servers the button shows: %v", n, ok)
		}
	}
}

// A filtered list is the servers the person asked for, so it doesn't end with a button for
// all the others too. A search under way keeps its progress and its Stop.
func TestFastestAreaUnderAFilter(t *testing.T) {
	r := newFastestRig(t, ukServers())
	tt := tester(r.a)
	filter := func(q string) {
		r.a.query = q
		r.a.refreshUI()
		tt.Frame()
		tt.Frame()
	}
	filter("Germany")
	if _, ok := tt.Find(fastestLabel); ok {
		t.Fatal("the filtered list offers every server's fastest")
	}
	filter("")
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	r.stream("s1")
	filter("Germany")
	if !tt.HasText("Tested 0 of 2") {
		t.Fatalf("the progress went: %v", tt.Texts())
	}
	if err := tt.Click("Stop testing"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find(fastestLabel); ok || r.a.fastest != nil {
		t.Fatal("the area stayed under the filter")
	}
	r.idle()
	r.wantSelections()
}

// A search can be stopped, and tells how it ended, even when the list has no place left for
// its area: nothing matches the filter, or a refresh left a single server.
func TestFastestKeepsItsStopWhenTheListEmpties(t *testing.T) {
	for name, change := range map[string]func(r *fastestRig){
		"no server matches the filter": func(r *fastestRig) { r.a.query = "nowhere" },
		"one server is left": func(r *fastestRig) {
			r.d.configs["s1"] = r.d.configs["s1"][:1]
			r.a.refreshLists()
			r.until("the shorter list", func() bool { return len(r.a.subscriptions.servers) == 1 })
		},
	} {
		t.Run(name, func(t *testing.T) {
			start := func() (*fastestRig, *ui.Tester) {
				r := newFastestRig(t, ukServers())
				tt := tester(r.a)
				tt.Advance(time.Second)
				picker := r.a.natural["servers"]
				if err := tt.Click(fastestLabel); err != nil {
					t.Fatal(err)
				}
				r.stream("s1")
				change(r)
				r.a.refreshUI()
				tt.Advance(time.Second)
				if r.a.query != "" && r.a.natural["servers"] != picker {
					t.Fatalf("typing resized the list from %v to %v", picker, r.a.natural["servers"])
				}
				return r, tt
			}

			r, tt := start()
			if !tt.HasText("Tested 0 of 2") {
				t.Fatalf("the progress went: %v", tt.Texts())
			}
			if err := tt.Click("Stop testing"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if _, ok := tt.Find(fastestLabel); ok || r.a.fastest != nil || tt.HasText("Tested 0 of 2") {
				t.Fatalf("the area stayed after Stop: %v", tt.Texts())
			}
			r.idle()
			r.wantNotices()

			r, tt = start()
			r.stream("s1").end <- io.EOF
			r.idle()
			tt.Advance(time.Second)
			if len(r.a.notices) != 1 || r.a.noticeByID[r.a.notices[0]].title != "No server responded" {
				t.Fatalf("notices = %q", r.a.notices)
			}
			r.wantSelections()
		})
	}
}

func TestFastestByKeyboard(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...) // the list has to scroll to it
	r := newFastestRig(t, f)
	tt := tester(r.a)
	for range 300 {
		if tt.Focused(fastestLabel) {
			break
		}
		tt.Key(0, ui.KeyTab)
		tt.Frame()
	}
	if !tt.Focused(fastestLabel) {
		t.Fatal("Tab doesn't reach the button")
	}
	tt.KeyPress(0, ui.KeyEnter)
	tt.Frame()
	tt.Frame()
	if r.a.fastest == nil || !tt.Focused("Stop testing") {
		t.Fatalf("running: %v; Stop has the focus: %v", r.a.fastest != nil, tt.Focused("Stop testing"))
	}
	r.stream("s1")
	tt.KeyPress(0, ui.KeyEnter)
	tt.Frame()
	tt.Frame()
	if r.a.fastest != nil || !tt.Focused(fastestLabel) {
		t.Fatalf("running: %v; the button has the focus: %v", r.a.fastest != nil, tt.Focused(fastestLabel))
	}
	r.idle()
}

// Other places that show servers and their latency tests don't switch the connection.
func TestFastestIsOnlyInTheServerList(t *testing.T) {
	for name, tc := range map[string]struct {
		open func(*app)
		test string
	}{
		"subscription page": {func(a *app) { a.openSubscription("s1") }, "Test all marzban configs"},
		"rule destination": {func(a *app) {
			a.newRule()
			a.rulePage.expanded = "destination"
			a.refreshUI()
		}, "Test all marzban configs"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			tc.open(a)
			tt := tester(a)
			tt.Advance(time.Second)
			if _, ok := tt.Find(tc.test); !ok {
				t.Fatal("the page isn't open")
			}
			for _, n := range tt.AccessAll() {
				if strings.Contains(strings.ToLower(n.Name), "fastest") {
					t.Fatalf("it has %q", n.Name)
				}
			}
		})
	}
}

// Each result of a long list updates text and colours in place: no row, header or button
// is built again.
func TestFastestStaysCheapOnALongList(t *testing.T) {
	const n = 2000
	f := ukServers()
	f.configs["s1"] = manyConfigs(n)
	r := newFastestRig(t, f)
	tt := tester(r.a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	r.a.serversList.ScrollToEnd()
	tt.Advance(500 * time.Millisecond)
	if err := tt.Click(fastestLabel); err != nil {
		t.Fatal(err)
	}
	s := r.stream("s1")
	tt.Frame()
	if first, last := r.a.serversList.Visible(); first < 0 || last-first > 24 {
		t.Fatalf("built rows %d..%d of %d", first, last, n)
	}
	list, before := r.a.serversList.list, tt.Stats()
	const offscreen = 1000
	for i := range 20 {
		r.answer(s, f.configs["s1"][offscreen+i].Id, int64(100+i))
		tt.Frame()
	}
	if made := tt.Stats().Made - before.Made; made != 0 || r.a.serversList.list != list {
		t.Fatalf("20 results made %d nodes", made)
	}
	if !tt.HasText("Tested 20 of 2000") {
		t.Fatalf("progress is missing: %v", tt.Texts())
	}
	for i, c := range f.configs["s1"] {
		if i < offscreen || i >= offscreen+20 {
			r.answer(s, c.Id, int64(5000-i))
		}
	}
	r.idle()
	r.wantSelections("s1/x1000")
}
