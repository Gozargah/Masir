package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// fakeLog is the daemon's log: it replays its history and follows, as the daemon does.
type fakeLog struct {
	marker bool // the daemon says where its history ends

	mu      sync.Mutex
	down    bool
	refuse  error
	history []*pb.LogEntry
	streams map[*fakeLogSub]bool
	opened  int
	between func() // runs once, as a stream of history alone has ended
}

type fakeLogSub struct {
	grpc.ClientStream
	log    *fakeLog
	ctx    context.Context
	follow bool
	replay []*pb.StreamLogsResponse
	live   chan *pb.LogEntry
	gone   chan struct{}
}

var errDaemonGone = status.Error(codes.Unavailable, "connection error: the daemon is gone")

func (l *fakeLog) status() (*pb.GetStatusResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return nil, errDaemonGone
	}
	return &pb.GetStatusResponse{Status: &pb.Status{LogReplayMarker: l.marker}}, nil
}

func (l *fakeLog) stream(ctx context.Context, r *pb.StreamLogsRequest) (grpc.ServerStreamingClient[pb.StreamLogsResponse], error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return nil, errDaemonGone
	}
	if l.refuse != nil {
		return nil, l.refuse
	}
	s := &fakeLogSub{log: l, ctx: ctx, follow: r.Follow, live: make(chan *pb.LogEntry, 10000), gone: make(chan struct{})}
	for _, e := range l.history {
		s.replay = append(s.replay, &pb.StreamLogsResponse{Entry: e})
	}
	if r.ReplayMarker && l.marker {
		s.replay = append(s.replay, &pb.StreamLogsResponse{ReplayComplete: true})
	}
	if l.streams == nil {
		l.streams = map[*fakeLogSub]bool{}
	}
	l.streams[s] = true
	l.opened++
	return s, nil
}

func (s *fakeLogSub) Recv() (*pb.StreamLogsResponse, error) {
	end := func(err error) (*pb.StreamLogsResponse, error) {
		s.log.mu.Lock()
		delete(s.log.streams, s)
		between := s.log.between
		if !s.follow {
			s.log.between = nil
		}
		s.log.mu.Unlock()
		if !s.follow && between != nil {
			between()
		}
		return nil, err
	}
	if s.ctx.Err() != nil {
		return end(s.ctx.Err())
	}
	if len(s.replay) > 0 {
		r := s.replay[0]
		s.replay = s.replay[1:]
		return r, nil
	}
	if !s.follow {
		return end(io.EOF)
	}
	select {
	case e := <-s.live:
		return &pb.StreamLogsResponse{Entry: e}, nil
	case <-s.gone:
		return end(errDaemonGone)
	case <-s.ctx.Done():
		return end(s.ctx.Err())
	}
}

func (l *fakeLog) write(entries ...*pb.LogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.history = append(l.history, entries...)
	for s := range l.streams {
		for _, e := range entries {
			s.live <- e
		}
	}
}

func (l *fakeLog) setDown(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
	if down {
		for s := range l.streams {
			close(s.gone)
		}
	}
}

func (l *fakeLog) counts() (open, opened int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.streams), l.opened
}

func entry(at int64, level, msg string) *pb.LogEntry {
	return &pb.LogEntry{TimestampMs: time.Now().Truncate(time.Hour).UnixMilli() + at, Level: level, Message: msg}
}

func entries(from, to int) (out []*pb.LogEntry) {
	for i := from; i < to; i++ {
		out = append(out, entry(int64(i), "info", fmt.Sprintf("line %d.", i)))
	}
	return out
}

func texts(lines []*logLine) (out []string) {
	for _, l := range lines {
		out = append(out, l.text)
	}
	return out
}

// followed is an app whose page follows log through the real reader.
func followed(t *testing.T, log *fakeLog) (*app, *mainQueue, *ui.Tester) {
	t.Helper()
	f := ukServers()
	f.daemonLog = log
	a := newTestApp(f)
	old := startLogReader
	startLogReader = func(a *app, read func()) { a.async(read) }
	q := queued(a)
	t.Cleanup(func() { a.leaveLogs(); q.work.Wait(); startLogReader = old })
	tt := newTestUI(a.view, panelWidth, logsHeight)
	tt.Frame()
	a.openLogs()
	tt.Advance(time.Second)
	return a, q, tt
}

func (q *mainQueue) untilLines(t *testing.T, a *app, want ...string) {
	t.Helper()
	defer func() {
		if t.Failed() {
			t.Logf("have %q", texts(a.logs.shown()))
		}
	}()
	q.until(t, fmt.Sprintf("the lines %q", want), func() bool { return slices.Equal(texts(a.logs.shown()), want) })
}

func TestLogsReplayThenFollowInOrder(t *testing.T) {
	for name, marker := range map[string]bool{"marker": true, "older daemon": false} {
		t.Run(name, func(t *testing.T) {
			// The same message in the same millisecond is two entries, not one.
			log := &fakeLog{marker: marker, history: []*pb.LogEntry{entry(1, "info", "one"), entry(2, "info", "twin"), entry(2, "info", "twin"), entry(3, "error", "three")}}
			if !marker {
				// Written after the history was read and before following began.
				log.between = func() { log.write(entry(4, "info", "between")) }
			}
			a, q, tt := followed(t, log)
			want := []string{"one", "twin", "twin", "three"}
			if !marker {
				want = append(want, "between")
			}
			q.untilLines(t, a, want...)
			log.write(entry(5, "info", "twin"), entry(6, "warn", "six"))
			q.untilLines(t, a, append(want, "twin", "six")...)
			tt.Advance(100 * time.Millisecond)
			for _, s := range []string{"three", "Error", "six", "Warning", "Info"} {
				if !tt.HasText(s) {
					t.Errorf("no %q in %q", s, tt.Texts())
				}
			}
			if a.logs.phase != logLive {
				t.Errorf("phase = %v", a.logs.phase)
			}
		})
	}
}

// A daemon that goes away leaves its last lines, and its replay on return adds only what
// the page doesn't have.
func TestLogsSurviveTheDaemon(t *testing.T) {
	for name, marker := range map[string]bool{"marker": true, "older daemon": false} {
		t.Run(name, func(t *testing.T) {
			log := &fakeLog{marker: marker, history: entries(0, 3)}
			a, q, tt := followed(t, log)
			q.untilLines(t, a, "line 0.", "line 1.", "line 2.")

			log.setDown(true)
			a.setUnreachable()
			q.until(t, "the stream to close", func() bool { open, _ := log.counts(); return open == 0 })
			tt.Advance(100 * time.Millisecond)
			if !tt.HasText("line 2.") || !tt.HasText("The service stopped. These are its last lines.") {
				t.Fatalf("after the daemon went away: %q", tt.Texts())
			}

			log.write(entries(3, 5)...)
			log.setDown(false)
			a.applyStatus(a.status)
			q.untilLines(t, a, "line 0.", "line 1.", "line 2.", "line 3.", "line 4.")
			log.write(entries(5, 6)...)
			q.untilLines(t, a, "line 0.", "line 1.", "line 2.", "line 3.", "line 4.", "line 5.")
			if open, _ := log.counts(); open != 1 {
				t.Errorf("%d streams are open", open)
			}
			tt.Advance(100 * time.Millisecond)
			if tt.HasText("The service stopped. These are its last lines.") {
				t.Error("still says the service stopped")
			}
		})
	}
}

func TestLeavingLogsClosesTheStream(t *testing.T) {
	for name, leave := range map[string]func(*app){
		"back":         func(a *app) { a.goBack() },
		"panel closes": func(a *app) { (&shell{a: a}).stop() },
	} {
		t.Run(name, func(t *testing.T) {
			log := &fakeLog{marker: true, history: entries(0, 3)}
			a, q, tt := followed(t, log)
			q.untilLines(t, a, "line 0.", "line 1.", "line 2.")
			leave(a)
			tt.Advance(time.Second)
			done := make(chan struct{})
			go func() { q.work.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the reader outlived its page")
			}
			if open, opened := log.counts(); open != 0 || opened != 1 || a.path != mainPath {
				t.Fatalf("%d of %d streams open on %q", open, opened, a.path)
			}
			before := a.uiLogs.Peek()
			log.write(entries(3, 4)...)
			time.Sleep(2 * logUpdateEvery)
			q.drain()
			if a.uiLogs.Peek() != before || len(a.logs.lines.all) != 3 {
				t.Fatal("a page nobody sees still takes lines")
			}
			// Opening it again starts from the daemon's history, once.
			a.openLogs()
			q.untilLines(t, a, "line 0.", "line 1.", "line 2.", "line 3.")
		})
	}
}

func TestLogBurstIsBoundedAndCheap(t *testing.T) {
	log := &fakeLog{marker: true, history: entries(0, 1000)}
	a, q, tt := followed(t, log)
	q.until(t, "the history", func() bool { return a.logs.phase == logLive })
	tt.Advance(100 * time.Millisecond)
	if n := len(a.logs.lines.all); n != logKeep {
		t.Fatalf("a history of 1000 left %d lines, want %d", n, logKeep)
	}

	made, updates := tt.Stats().Made, a.uiLogs.Peek()
	start := time.Now()
	log.write(entry(1000, "error", "the one that matters"))
	log.write(entries(1001, 6000)...)
	q.until(t, "the burst", func() bool {
		all := a.logs.lines.all
		return all[len(all)-1].text == "line 5999."
	})
	if n, most := a.uiLogs.Peek()-updates, uint64(time.Since(start)/logUpdateEvery)+2; n > most {
		t.Errorf("5000 lines made %d updates in %v, want at most %d", n, time.Since(start), most)
	}
	tt.Advance(100 * time.Millisecond)
	if n := tt.Stats().Made - made; n > 200 {
		t.Errorf("the burst built %d nodes, want only the rows in view", n)
	}
	if len(a.logs.lines.all) != logKeep || !tt.HasText("line 5999.") {
		t.Errorf("%d lines, showing %q", len(a.logs.lines.all), tt.Texts())
	}
	if got := texts(a.logs.lines.problems); !slices.Equal(got, []string{"the one that matters"}) {
		t.Errorf("the burst pushed the error out: %q", got)
	}
}

func TestLogLinesStayBounded(t *testing.T) {
	var gathered, l logLines
	for i := range 5000 {
		gathered.push(&logLine{level: logError, text: fmt.Sprint(i)})
		if len(gathered.all) > 2*logKeep || len(gathered.problems) > 2*logKeepProblems {
			t.Fatalf("%d and %d lines wait", len(gathered.all), len(gathered.problems))
		}
	}
	l.add(gathered)
	l.add(logLines{})
	if len(l.all) != logKeep || len(l.problems) != logKeepProblems {
		t.Fatalf("holds %d and %d", len(l.all), len(l.problems))
	}
	for i, line := range l.all {
		if line.text != fmt.Sprint(5000-logKeep+i) {
			t.Fatalf("line %d is %q", i, line.text)
		}
	}
	if long := newLogLine(entry(0, "info", strings.Repeat("سلام ", 5000))); len(long.text) > logTextMax+len("…") || !strings.HasSuffix(long.text, "…") {
		t.Errorf("a long line keeps %d bytes", len(long.text))
	}
}

// showLines puts entries on the page as the reader would, without a reader.
func showLines(a *app, entries ...*pb.LogEntry) {
	var l logLines
	for _, e := range entries {
		if line := newLogLine(e); line != nil {
			l.push(line)
		}
	}
	a.logs.lines.add(l)
	a.logs.phase = logLive
	bump(a.uiLogs)
}

func openLogPage(a *app, entries ...*pb.LogEntry) *ui.Tester {
	tt := newTestUI(a.view, panelWidth, logsHeight)
	tt.Frame()
	a.openLogs()
	showLines(a, entries...)
	tt.Advance(time.Second)
	return tt
}

func TestLogsHoldNoSecrets(t *testing.T) {
	secrets := []string{
		"provider.example", "s3cret-token", "vless://", "5f0c1f8e-1111-4222-8333-944455556666", "server.example.net", "198.51.100.7",
		"2001:db8::7", "hunter2", "/Users/someone", "someone@mail.example", "Home VPS", "\x1b", "\x07", "[31m",
	}
	a := newTestApp(ukServers())
	tt := openLogPage(a,
		entry(1, "info", "fetch https://provider.example/sub?token=s3cret-token\ndial vless://5f0c1f8e-1111-4222-8333-944455556666@server.example.net:443#Home"),
		entry(2, "warn", "\x1b[31mdial tcp 198.51.100.7:443\x1b[0m and [2001:db8::7]:443\x07, pass\x1b[1mword=hunter2"),
		entry(3, "error", "open /Users/someone/.config/masir/x: denied for someone@mail.example"),
		entry(4, "info", "proxy set to Home VPS"),
		entry(4, "info", "subscription Home VPS refreshed (3 configs)"),
	)
	if err := tt.Click("Copy Log"); err != nil {
		t.Fatal(err)
	}
	copied, screen := tt.Clipboard(), strings.Join(tt.Texts(), "\n")
	for _, s := range secrets {
		if strings.Contains(copied, s) {
			t.Errorf("the copied log holds %q:\n%s", s, copied)
		}
		if strings.Contains(screen, s) {
			t.Errorf("the page shows %q:\n%s", s, screen)
		}
	}
	for _, want := range []string{"Masir log: 5 lines, times in UTC\nApp v0.1.0 · background service v0.1.0 · ", " [warn", " [error] open <path>: denied for <email>\n", "\n    dial <"} {
		if !strings.Contains(copied, want) {
			t.Errorf("no %q in the copied log:\n%s", want, copied)
		}
	}
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("Copied") || len(a.notices) != 0 {
		t.Errorf("the button doesn't say it copied; notices = %q", a.notices)
	}
}

func TestLogFilter(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openLogPage(a, entry(1, "info", "fine"), entry(2, "warning", "careful"), entry(3, "error", "broken"), entry(4, "debug", "detail"), entry(5, "", "plain"))
	if err := tt.Click("Warnings & Errors"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	for text, want := range map[string]bool{"fine": false, "careful": true, "broken": true, "detail": false, "plain": false} {
		if tt.HasText(text) != want {
			t.Errorf("shows %q: %v, want %v", text, !want, want)
		}
	}
	if err := tt.Click("Copy Log"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); !strings.HasPrefix(got, "Masir log: 2 lines, only warnings and errors, ") || strings.Contains(got, "fine") || !strings.Contains(got, "careful") {
		t.Errorf("copied %q", got)
	}
	showLines(a, entry(6, "error", "again"), entry(7, "info", "quiet"))
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("again") || tt.HasText("quiet") {
		t.Errorf("new lines pass the filter wrong: %q", tt.Texts())
	}
	if err := tt.Click("All"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("quiet") {
		t.Errorf("all lines: %q", tt.Texts())
	}
}

func TestLogFollowsUntilScrolledAway(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openLogPage(a, entries(0, 100)...)
	if !tt.HasText("line 99.") || tt.HasText("Newest") {
		t.Fatalf("doesn't open at the newest line: %q", tt.Texts())
	}
	showLines(a, entries(100, 110)...)
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("line 109.") {
		t.Fatalf("doesn't follow: %q", tt.Texts())
	}
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: logsHeight / 2}, 0, -600)
	tt.Advance(100 * time.Millisecond)
	inView := func() string {
		for i := range 200 {
			if r, ok := tt.Find(fmt.Sprintf("line %d.", i)); ok && r.Y > 100 {
				return fmt.Sprint(i, r.Y)
			}
		}
		return "nothing"
	}
	before := inView()
	showLines(a, entries(110, 130)...)
	tt.Advance(100 * time.Millisecond)
	if tt.HasText("line 129.") || inView() != before {
		t.Fatalf("new lines moved someone who scrolled away: %s, then %s", before, inView())
	}
	if err := tt.Click("Newest"); err != nil {
		t.Fatal(err)
	}
	showLines(a, entries(130, 131)...)
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("line 130.") || tt.HasText("Newest") {
		t.Fatalf("doesn't follow again: %q", tt.Texts())
	}
}

func TestLogEmptyStates(t *testing.T) {
	const later = "Nothing logged yet"
	for name, tc := range map[string]struct {
		set  func(*app)
		want []string
	}{
		"reading":    {func(a *app) {}, []string{"Reading the log…"}},
		"off":        {func(a *app) { a.logs.phase = logLive }, []string{later, "Masir is off. Turn it on, and what it does shows here."}},
		"on":         {func(a *app) { a.logs.phase = logLive; connect(a) }, []string{later, "What Masir does shows here as it happens."}},
		"no daemon":  {func(a *app) { a.setUnreachable() }, []string{"No log to show", "Masir's background service is not running. Its log shows here when it's back."}},
		"refused":    {func(a *app) { a.logs.phase = logFailed }, []string{"Couldn't read the log", "Masir keeps trying."}},
		"no problem": {func(a *app) { showLines(a, entries(0, 1)...); a.logs.problems = true }, []string{"No warnings or errors"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			tt := openLogPage(a)
			a.logs.phase = logReading
			tc.set(a)
			bump(a.uiLogs)
			tt.Advance(time.Second)
			for _, want := range tc.want {
				if !tt.HasText(want) {
					t.Errorf("no %q in %q", want, tt.Texts())
				}
			}
			if tt.Click("Copy Log"); tt.Clipboard() != "" {
				t.Error("copied a log with no lines")
			}
		})
	}
}

func TestLogRefusedThenRead(t *testing.T) {
	log := &fakeLog{marker: true, refuse: status.Error(codes.PermissionDenied, "no"), history: entries(0, 1)}
	a, q, _ := followed(t, log)
	q.until(t, "the refusal", func() bool { return a.logs.phase == logFailed })
	log.mu.Lock()
	log.refuse = nil
	log.mu.Unlock()
	q.untilLines(t, a, "line 0.")
}

// The logs were opened to make sense of the results, so they are still there on return.
func TestLogsOpenFromTroubleshootingAndKeepItsResults(t *testing.T) {
	a := newTestApp(ukServers())
	runs := 0
	troubleshootChecks = func() []doctor.Check { runs++; return fakeChecks(brokenResults) }
	tt := openChecks(t, a)
	troubleshootingScrollToEnd(tt)
	if err := tt.Click("Show Logs"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.path != logsPath || !tt.HasText("Recent Logs") {
		t.Fatalf("path = %q", a.path)
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.path != troubleshootingPath || runs != 1 || !tt.HasText("2 problems found") {
		t.Fatalf("on %q after %d runs: %q", a.path, runs, tt.Texts())
	}
	a.goBack()
	a.openTroubleshooting()
	if runs != 2 {
		t.Errorf("opening the page again ran the checks %d times in all, want 2", runs)
	}
}

func TestLogsLayout(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openLogPage(a, entries(0, 100)...)
	filter, ok := tt.Find("All")
	card, ok1 := tt.Find("Log")
	btn, ok2 := tt.Find("Copy Log")
	if !ok || !ok1 || !ok2 {
		t.Fatal("the page misses a part")
	}
	const border = 1
	if card.Y < filter.Y+filter.H || btn.Y < card.Y+card.H || btn.Y+btn.H > logsHeight-pageInset+0.5 {
		t.Errorf("filter %v, log %v, button %v", filter, card, btn)
	}
	a.setUnreachable()
	tt.Advance(100 * time.Millisecond)
	if stopped, _ := tt.Find("Log"); stopped != card {
		t.Errorf("the log moved from %v to %v as the service stopped", card, stopped)
	}
	if card.X < pageInset || card.X+card.W > panelWidth-pageInset+0.5 || card.W < panelWidth-2*(pageInset+border)-0.5 || card.H < 300 {
		t.Errorf("log at %v", card)
	}
}

func logsSnapshot(do func(*app)) func(*app, *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		tt.Resize(panelWidth, logsHeight)
		tt.Frame()
		a.openLogs()
		do(a)
		bump(a.uiLogs)
	}
}

func logsSnapshotLines(a *app) {
	connect(a)
	var older []*pb.LogEntry
	for i := range 40 {
		older = append(older, entry(int64(i)*1000, "info", "settings updated"))
	}
	showLines(a, older...)
	showLines(a,
		entry(61_000, "info", "masir turned on in 412 ms (validate 80 ms, start 301 ms)"),
		entry(61_200, "info", "xray started (tunnel)"),
		entry(65_400, "debug", "app/dispatcher: sniffed domain: www.example.com"),
		entry(71_000, "warn", "proxy/vless/outbound: failed to find an available destination > dial tcp 198.51.100.7:443: i/o timeout"),
		entry(71_900, "info", "proxy set to 🇩🇪 Home VPS"),
		entry(75_000, "error", "UpdateSubscription: fetch https://provider.example/sub?token=s3cret: 403 Forbidden\nretry through the proxy: connection refused"),
		entry(80_000, "info", "subscription altered: marzban"),
	)
}

func logsProblemsSnapshot(a *app, tt *ui.Tester) {
	logsSnapshot(logsSnapshotLines)(a, tt)
	tt.Advance(time.Second)
	_ = tt.Click("Warnings & Errors")
}

func logsScrolledSnapshot(a *app, tt *ui.Tester) {
	logsSnapshot(logsSnapshotLines)(a, tt)
	tt.Advance(time.Second)
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: logsHeight / 2}, 0, -300)
}
