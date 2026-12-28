package main

import (
	"context"
	"errors"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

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
	if err := tt.Click("Use the fastest server"); err != nil {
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
	if err := tt.Click("Use the fastest server"); err != nil {
		t.Fatal(err)
	}
	old := r.stream("s1")
	tt.Frame()
	if !tt.HasText("0/2") || len(r.a.testing) != 2 {
		t.Fatalf("no progress: testing = %v, texts = %v", r.a.testing, tt.Texts())
	}
	r.answer(old, "c2", 42)
	tt.Frame()
	if !tt.HasText("1/2") {
		t.Fatalf("progress did not advance: %v", tt.Texts())
	}
	if err := tt.Click("Stop testing"); err != nil {
		t.Fatal(err)
	}
	if old.ctx.Err() == nil || len(r.a.testing) != 0 {
		t.Fatalf("still testing %v, stream: %v", r.a.testing, old.ctx.Err())
	}
	tt.Frame()
	if tt.HasText("1/2") {
		t.Fatal("the progress stayed after Stop")
	}

	// A new search before the old stream has wound down tests every server again, and
	// the old stream's end can't take a row from it.
	if err := tt.Click("Use the fastest server"); err != nil {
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
	r.a.useFastest(allServers)
	r.answer(r.stream("s1"), "c1", 0)
	r.answer(r.stream("s1"), "c2", 120)
	r.answer(r.stream("s2"), "c3", 0)
	r.answer(r.stream("s2"), "c4", 80)
	r.stream("s3").end <- errors.New("the daemon could not test it")
	r.idle()
	r.wantSelections("s2/c4")
	r.wantNotices()
}

func TestFastestSaysWhenNoServerResponded(t *testing.T) {
	r := newFastestRig(t, ukServers())
	r.a.useFastest(allServers)
	r.answer(r.stream("s1"), "c1", 0)
	r.answer(r.stream("s1"), "c2", 0)
	r.idle()
	r.wantSelections()
	r.wantNotices("No server responded")
	if r.a.open != sectionServers {
		t.Fatal("the list closed though nothing was selected")
	}

	// A test that couldn't run says so instead of blaming the servers, and says it once.
	r = newFastestRig(t, multiSubDaemon())
	r.a.useFastest(allServers)
	for _, sub := range []string{"s1", "s2", "s3"} {
		r.stream(sub).end <- errors.New("the daemon could not test it")
	}
	r.idle()
	r.wantSelections()
	if len(r.a.notices) != 1 || r.a.noticeByID[r.a.notices[0]].title != "Couldn't complete the latency test" {
		t.Fatalf("notices = %q", r.a.notices)
	}
}

func TestFastestKeepsAServerThatIsAlreadySelected(t *testing.T) {
	r := newFastestRig(t, ukServers())
	r.a.useFastest(allServers)
	r.answer(r.stream("s1"), "c1", 30)
	r.answer(r.stream("s1"), "c2", 60)
	r.idle()
	r.wantSelections()
	r.wantNotices("The fastest server is already selected")
}

func TestFastestWaitsForTestsAlreadyRunning(t *testing.T) {
	r := newFastestRig(t, ukServers())
	r.a.testServers(server{key: serverKey{"s1", "c2"}})
	running := r.stream("s1")
	r.a.useFastest(allServers)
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
	r.a.useFastest(allServers)
	r.a.stopFastest()
	if running.ctx.Err() != nil || len(r.a.testing) != 1 || !r.a.testing[serverKey{"s1", "c2"}] {
		t.Fatalf("testing = %v, stream: %v", r.a.testing, running.ctx.Err())
	}
	running.end <- io.EOF
	r.idle()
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
			r.a.useFastest(allServers)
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
	r.a.useFastest(allServers)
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
	r.a.useFastest(allServers)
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

func TestFastestSkipsAServerARefreshTookAway(t *testing.T) {
	f := multiSubDaemon()
	r := newFastestRig(t, f)
	r.a.useFastest(allServers)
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

func TestFastestWithinAGroup(t *testing.T) {
	f := multiSubDaemon()
	f.subs[2].Configs = f.subs[2].Configs[:1]
	f.configs["s3"] = f.subs[2].Configs
	r := newFastestRig(t, f)
	r.a.favourites = map[string]bool{"s1/c2": true, "s3/c5": true}
	r.a.favouritesRev++
	r.a.refreshUI()
	tt := tester(r.a)
	if _, ok := tt.Find("Use the fastest server in US Fast"); ok {
		t.Fatal("a group of one server offers its fastest")
	}
	if err := tt.Click("Use the fastest server in Favourites"); err != nil {
		t.Fatal(err)
	}
	s1, s3 := r.stream("s1"), r.stream("s3")
	if r.opened() != 2 || !slices.Equal(s1.ids, []string{"c2"}) || !slices.Equal(s3.ids, []string{"c5"}) {
		t.Fatalf("tested %v and %v in %d streams", s1.ids, s3.ids, r.opened())
	}
	r.answer(s1, "c2", 50)

	// Another group's search takes over from this one.
	if err := tt.Click("Use the fastest server in Germany VPN"); err != nil {
		t.Fatal(err)
	}
	s2 := r.stream("s2")
	r.answer(s2, "c3", 70)
	r.answer(s2, "c4", 60)
	r.idle()
	r.wantSelections("s2/c4")
}

func TestFastestInSubscriptionDetails(t *testing.T) {
	r := newFastestRig(t, ukServers())
	r.a.openSubscription("s1")
	tt := tester(r.a)
	if err := tt.Click("Use the fastest server in marzban"); err != nil {
		t.Fatal(err)
	}
	s := r.stream("s1")
	r.answer(s, "c1", 80)
	tt.Frame()
	if !tt.HasText("1/2") {
		t.Fatalf("no progress in the header: %v", tt.Texts())
	}
	r.answer(s, "c2", 20)
	r.idle()
	r.wantSelections("s1/c2")
	if len(r.a.notices) != 1 || r.a.noticeByID[r.a.notices[0]].kind != "success" {
		t.Fatalf("notices = %q", r.a.notices)
	}
	if r.a.path != subscriptionDetailsPath {
		t.Fatal("the page closed")
	}
}

// A rule's destination picker shows the same groups, but choosing there pins a rule.
func TestRuleDestinationsOfferNoFastestServer(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.rulePage.expanded = "destination"
	a.refreshUI()
	tt := tester(a)
	tt.Advance(time.Second)
	if _, ok := tt.Find("Test all marzban configs"); !ok {
		t.Fatal("the destination picker isn't open")
	}
	if _, ok := tt.Find("Use the fastest server in marzban"); ok {
		t.Fatal("the destination picker can switch the connection")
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
	if err := tt.Click("Use the fastest server"); err != nil {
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
	if !tt.HasText("20/2000") {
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
