package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// fakeChecks are the page's checks with results the test chose, by ID; the rest pass.
// They have the app's own names and never look at the machine.
func fakeChecks(results map[string]doctor.Result) []doctor.Check {
	summaries := map[string]string{"daemon": "running", "versions": "both 0.1.0", "daemon-error": "none", "xray": "v26.1.1", "proxy-port": "in use by Masir",
		"proxy-reach": "143 ms", "tunnel": "utun4 · 10.10.20.1", "dns": "12 ms", "local-dns": "127.0.0.1:53", "routing": "3 rules"}
	var checks []doctor.Check
	for _, c := range doctor.ChecksFor(doctor.App) {
		summary, portable := summaries[c.ID]
		if !portable {
			continue // the same list on every OS
		}
		r, chosen := results[c.ID]
		if !chosen {
			r = doctor.Result{State: doctor.OK, Detail: c.Title + " is fine.", Summary: summary}
		}
		c.Run = func(context.Context, doctor.Env) doctor.Result { return r }
		checks = append(checks, c)
	}
	return checks
}

var (
	offResults = map[string]doctor.Result{
		"xray":        {State: doctor.Skip, Detail: "Masir is off, so Xray is too."},
		"proxy-port":  {State: doctor.OK, Detail: "The proxy port 127.0.0.1:7890 is free.", Summary: "free"},
		"proxy-reach": {State: doctor.Skip, Detail: "The proxy is not running, so there is nothing to reach."},
		"tunnel":      {State: doctor.Skip, Detail: "The tunnel is off."},
		"local-dns":   {State: doctor.Skip, Detail: "The tunnel is off, so Masir's own DNS is not in use."},
	}
	brokenResults = map[string]doctor.Result{
		"daemon-error": {State: doctor.Fail, Detail: "Masir couldn't connect, so no traffic goes through it.",
			Cause: `failed to start Xray: listen tcp 203.0.113.9:7890: bind: address already in use`,
			Fix:   "That port is busy. Choose another port. For the details, run `masir logs --level error`."},
		"proxy-port": {State: doctor.Fail, Detail: "Another program is using 127.0.0.1:7890, so Masir can't open its proxy port.",
			Fix: "Quit that program, often another proxy or VPN app, or choose another Port Number in Settings. Then turn Masir on."},
		"versions": {State: doctor.Warn, Detail: "The app is 0.2.0 but its background service is 0.1.0, so the update is half finished.",
			Fix: "Update Masir in Settings. If the versions still differ, restart the service with `masir daemon restart`."},
		"tunnel": {State: doctor.Skip, Detail: "The tunnel is off."},
	}
)

func useChecks(t *testing.T, checks ...doctor.Check) {
	t.Helper()
	old := troubleshootChecks
	troubleshootChecks = func() []doctor.Check { return checks }
	t.Cleanup(func() { troubleshootChecks = old })
}

func connect(a *app) {
	a.status.Settings.Power, a.status.XrayRunning = true, true
	a.refreshUI()
}

// openChecks opens the page at the size the panel gives it, with its run finished.
func openChecks(t *testing.T, a *app) *ui.Tester {
	t.Helper()
	tt := newTestUI(a.view, panelWidth, troubleshootingHeight)
	tt.Frame()
	a.openTroubleshooting()
	tt.Advance(time.Second)
	return tt
}

// mainQueue stands in for the main thread: work runs on goroutines, as in the app, and
// what they post waits until the test, which owns the view, runs it.
type mainQueue struct {
	mu    sync.Mutex
	posts []func()
	work  sync.WaitGroup
}

func queued(a *app) *mainQueue {
	q := &mainQueue{}
	a.async = func(fn func()) { q.work.Go(fn) }
	a.post = func(fn func()) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.posts = append(q.posts, fn)
	}
	return q
}

func (q *mainQueue) drain() {
	q.mu.Lock()
	posts := q.posts
	q.posts = nil
	q.mu.Unlock()
	for _, fn := range posts {
		fn()
	}
}

// until runs what was posted until ok, as the main thread would.
func (q *mainQueue) until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		q.drain()
	}
}

func TestTroubleshootingOpensFromSettingsAndPasses(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	connect(a)
	tt := openSettings(t, a)
	before := len(f.calls)
	clickInSettings(t, tt, "Check Now")
	if a.path != troubleshootingPath {
		t.Fatalf("path = %q", a.path)
	}
	tt.Advance(time.Second)
	for _, want := range []string{"Troubleshooting", "No problems found", "Background Service", "Proxy Connection", "143 ms", "Copy Report", "Check Again"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("Open Settings") || tt.HasText("Skipped") {
		t.Errorf("a clean run gives advice: %q", tt.Texts())
	}
	for _, call := range f.calls[before:] {
		t.Errorf("checking called the daemon to %q; it may only read", call)
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.path != settingsPath {
		t.Fatalf("Back went to %q, want Settings", a.path)
	}
}

func TestTroubleshootingShowsWhatToDo(t *testing.T) {
	a := newTestApp(ukServers())
	a.cli, a.cliChecked = cliStatus{installed: true}, true
	connect(a)
	useChecks(t, fakeChecks(brokenResults)...)
	tt := openChecks(t, a)
	for _, want := range []string{
		"2 problems found", "And 1 more thing to look at. See what to do below.",
		brokenResults["proxy-port"].Detail, brokenResults["proxy-port"].Fix,
		"That port is busy. Choose another port. For the details, run masir logs --level error.",
		"masir daemon restart", "The tunnel is off.", "Skipped",
	} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("Install the command line tool in Settings to run it.") {
		t.Error("the page asks for a command line tool that is installed")
	}
	// Problems come before warnings, whatever order the checks have.
	port, _ := tt.Find("Proxy Port problem")
	versions, _ := tt.Find("Versions problem")
	if port.H == 0 || versions.Y < port.Y+port.H {
		t.Errorf("warning at %v, problem at %v; want the problem first", versions, port)
	}
	if err := tt.Click("Copy masir logs --level error"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != "masir logs --level error" {
		t.Errorf("copied %q", got)
	}
}

func TestTroubleshootingSaysTheCommandNeedsTheTool(t *testing.T) {
	a := newTestApp(ukServers())
	a.cli, a.cliChecked = cliStatus{}, true
	useChecks(t, fakeChecks(brokenResults)...)
	tt := openChecks(t, a)
	if !tt.HasText("Install the command line tool in Settings to run it.") {
		t.Errorf("a command is offered to someone who can't run it: %q", tt.Texts())
	}
}

func TestTroubleshootingSaysWhenMasirIsOff(t *testing.T) {
	a := newTestApp(ukServers())
	useChecks(t, fakeChecks(offResults)...)
	tt := openChecks(t, a)
	if !tt.HasText("Masir is off, so its connection wasn't checked. Turn it on and check again.") {
		t.Errorf("a run with Masir off reads as a clean one: %q", tt.Texts())
	}
}

// Advice that names Settings goes there: back to it when the page was opened from it.
func TestTroubleshootingOpensSettings(t *testing.T) {
	for _, fromSettings := range []bool{false, true} {
		a := newTestApp(ukServers())
		useChecks(t, fakeChecks(map[string]doctor.Result{"proxy-port": brokenResults["proxy-port"]})...)
		if fromSettings {
			a.openPage(settingsPath)
		}
		tt := openChecks(t, a)
		if err := tt.Click("Open Settings"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if a.path != settingsPath {
			t.Fatalf("path = %q, want Settings", a.path)
		}
		a.goBack()
		want := troubleshootingPath
		if fromSettings {
			want = mainPath
		}
		if a.path != want {
			t.Errorf("from settings %v: Back goes to %q, want %q", fromSettings, a.path, want)
		}
	}
}

// Each visit remembers where it was opened from: a later one, opened from Settings, doesn't
// change where the first one's button leads.
func TestTroubleshootingRemembersEachVisit(t *testing.T) {
	a := newTestApp(ukServers())
	useChecks(t, fakeChecks(map[string]doctor.Result{"proxy-port": brokenResults["proxy-port"]})...)
	tt := openChecks(t, a) // from the main page
	a.openPage(settingsPath)
	a.openTroubleshooting()
	a.goBack()
	a.goBack()
	tt.Advance(time.Second)
	if a.path != troubleshootingPath {
		t.Fatalf("path = %q, want the first visit to Troubleshooting", a.path)
	}
	if err := tt.Click("Open Settings"); err != nil {
		t.Fatal(err)
	}
	if a.path != settingsPath {
		t.Errorf("Open Settings goes to %q", a.path)
	}
}

func TestConnectionErrorLeadsToTroubleshooting(t *testing.T) {
	a := newTestApp(ukServers())
	a.status.LastError = "failed to start Xray: listen tcp 127.0.0.1:7890: bind: address already in use"
	tt := tester(a)
	if err := tt.Click("Check for Problems"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.path != troubleshootingPath || !tt.HasText("CHECKS") {
		t.Fatalf("path = %q, texts = %q", a.path, tt.Texts())
	}
}

// gatedChecks are two checks that finish when the test says so.
func gatedChecks() (checks []doctor.Check, release map[string]chan doctor.Result) {
	release = map[string]chan doctor.Result{"xray": make(chan doctor.Result, 4), "dns": make(chan doctor.Result, 4)}
	for _, id := range []string{"xray", "dns"} {
		gate := release[id]
		checks = append(checks, doctor.Check{ID: id, Title: strings.ToUpper(id), Group: "Network", Run: func(ctx context.Context, _ doctor.Env) doctor.Result {
			select {
			case r := <-gate:
				return r
			case <-ctx.Done():
				return doctor.Result{State: doctor.Skip, Detail: "cancelled"}
			}
		}})
	}
	return checks, release
}

func TestTroubleshootingShowsResultsAsTheyLand(t *testing.T) {
	a := newTestApp(ukServers())
	connect(a)
	checks, release := gatedChecks()
	useChecks(t, checks...)
	q := queued(a)
	tt := openChecks(t, a) // returns while both checks still run: nothing waits in a frame
	if !tt.HasText("0 of 2 done") || !a.checks.running {
		t.Fatalf("no progress shown: %q", tt.Texts())
	}
	release["dns"] <- doctor.Result{State: doctor.Fail, Detail: "No names.", Fix: "Fix the names."}
	q.until(t, "the first result", func() bool { return a.checks.done == 1 })
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("1 of 2 done") || !tt.HasText("Problem") || tt.HasText("Fix the names.") {
		t.Fatalf("after one result: %q", tt.Texts())
	}
	if err := tt.Click("Check Again"); err == nil && a.checks.done != 1 {
		t.Fatal("a second run started over the first")
	}
	release["xray"] <- doctor.Result{State: doctor.OK, Detail: "fine", Summary: "v1"}
	q.until(t, "the end of the run", func() bool { return !a.checks.running })
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("1 problem found") || !tt.HasText("Fix the names.") {
		t.Fatalf("finished: %q", tt.Texts())
	}

	// Again, with the problem gone.
	if err := tt.Click("Check Again"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("0 of 2 done") || tt.HasText("Fix the names.") {
		t.Fatalf("the new run shows the old one: %q", tt.Texts())
	}
	release["dns"] <- doctor.Result{State: doctor.OK, Detail: "fine", Summary: "5 ms"}
	release["xray"] <- doctor.Result{State: doctor.OK, Detail: "fine", Summary: "v1"}
	q.until(t, "the end of the second run", func() bool { return !a.checks.running })
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("No problems found") {
		t.Fatalf("second run: %q", tt.Texts())
	}
	q.work.Wait()
}

// Leaving the page, by Back or by closing the panel, ends its run.
func TestLeavingTroubleshootingEndsTheRun(t *testing.T) {
	for name, leave := range map[string]func(*app){
		"back":         func(a *app) { a.goBack() },
		"panel closes": func(a *app) { (&shell{a: a}).stop() },
	} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			checks, _ := gatedChecks()
			useChecks(t, checks...)
			q := queued(a)
			tt := openChecks(t, a)
			leave(a)
			tt.Advance(time.Second)
			if a.path != mainPath || a.checks.running {
				t.Fatalf("path %q, running %v", a.path, a.checks.running)
			}
			done := make(chan struct{})
			go func() { q.work.Wait(); close(done) }()
			select {
			case <-done: // the checks saw their context end; nothing released them
			case <-time.After(10 * time.Second):
				t.Fatal("the run outlived its page")
			}
			q.drain()
			if a.checks.done != 0 {
				t.Fatalf("a run nobody watches still reported %d results", a.checks.done)
			}
		})
	}
}

// The report is made to be pasted in public.
func TestTroubleshootingReportHoldsNoSecrets(t *testing.T) {
	secrets := []string{
		"provider.example", "s3cret-token", "vless://", "5f0c1f8e-1111-4222-8333-944455556666", "server.example.net", "198.51.100.7",
		"2001:db8::7", "hunter2", "/Users/someone", "someone@mail.example", "203.0.113.9",
	}
	cause := "fetch https://provider.example/sub?token=s3cret-token: dial vless://5f0c1f8e-1111-4222-8333-944455556666@server.example.net:443#Home:\n" +
		"dial tcp 198.51.100.7:443 and [2001:db8::7]:443, password=hunter2, open /Users/someone/.config/masir/x: denied for someone@mail.example"
	a := newTestApp(ukServers())
	connect(a)
	useChecks(t, fakeChecks(map[string]doctor.Result{
		"daemon-error": brokenResults["daemon-error"],
		// Every field, in case a check ever quotes an error in the wrong one.
		"proxy-reach": {State: doctor.Warn, Detail: cause, Cause: cause, Fix: cause + " Run `masir logs --level error`."},
		"dns":         {State: doctor.Fail, Detail: "`" + cause, Cause: cause, Fix: "An unclosed `" + cause},
	})...)
	tt := openChecks(t, a)
	if err := tt.Click("Copy Report"); err != nil {
		t.Fatal(err)
	}
	report := tt.Clipboard()
	for _, s := range secrets {
		if strings.Contains(report, s) {
			t.Errorf("the report holds %q:\n%s", s, report)
		}
	}
	for _, want := range []string{
		"Masir troubleshooting report: 2 problems found", "App v0.1.0 · background service v0.1.0",
		"[FAIL] Last Error: Masir couldn't connect, so no traffic goes through it.", "bind: address already in use",
		"run `masir logs --level error`.", "[OK] Rules: Rules is fine.",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("no %q in the report:\n%s", want, report)
		}
	}
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("Copied") || len(a.notices) != 0 {
		t.Errorf("the button doesn't say it copied; notices = %q", a.notices)
	}
}

// The daemon's last error can name a server without quoting it.
func TestTroubleshootingReportHoldsNoServerNames(t *testing.T) {
	for lastError, want := range map[string]string{
		"compose: pinned config Home: my VPS (2): invalid character 'x' in literal":                                        "Cause: compose: pinned config <name>: invalid character <str> in literal\n",
		"xray config: infra/conf: failed to build outbound config with tag Home VPS > infra/conf: unknown config id: nope": "Cause: xray config: infra/conf: failed to build outbound config with tag <name> > infra/conf: unknown config id: nope\n",
	} {
		a := newTestApp(ukServers())
		connect(a)
		useChecks(t, fakeChecks(map[string]doctor.Result{"daemon-error": {State: doctor.Fail, Detail: "Masir couldn't connect.", Cause: lastError}})...)
		openChecks(t, a)
		if report := a.checks.report(a.version); !strings.Contains(report, want) || strings.Contains(report, "VPS") {
			t.Errorf("no %q in the report:\n%s", want, report)
		}
	}
}

// The advice is useless without the file or the host it is about, and those are the app's
// own words. The same names inside something private don't shield it.
func TestTroubleshootingReportKeepsTheNamesTheChecksWrote(t *testing.T) {
	const (
		looked = "This device looked up example.com in 12 ms."
		rule   = "Pick another server, and make sure no rule blocks www.gstatic.com, the address of the test."
		file   = "Restore the file routing.json in Masir's settings folder from a backup, or add the rules again. `masir rules list` shows the same error."
	)
	a := newTestApp(ukServers())
	connect(a)
	useChecks(t, fakeChecks(map[string]doctor.Result{
		"dns":         {State: doctor.OK, Detail: looked},
		"proxy-reach": {State: doctor.Warn, Detail: "A test request through the proxy was refused (HTTP 403).", Fix: rule},
		"routing":     {State: doctor.Fail, Detail: "Saved rule 1 is damaged, so your rules can't load.", Cause: "lookup example.com on 198.51.100.7:53", Fix: file},
		"tunnel": {State: doctor.Warn, Detail: "open /Users/someone/My Files/routing.json: denied\nhttps://provider.example/www.gstatic.com?key=s3cret",
			Fix: "Ask vps.example.com or \"Home routing.json\" about it"},
	})...)
	openChecks(t, a)
	report := a.checks.report(a.version)
	for _, want := range []string{looked, rule, file, "Cause: lookup <domain> on <ip>:53", "[WARN] Tunnel: open <path>: denied <redacted>\n"} {
		if !strings.Contains(report, want) {
			t.Errorf("no %q in the report:\n%s", want, report)
		}
	}
	for _, secret := range []string{"someone", "My ", "Files", "provider", "s3cret", "vps", "Home"} {
		if strings.Contains(report, secret) {
			t.Errorf("the report holds %q:\n%s", secret, report)
		}
	}
}

// "No problems found" means less when the connection wasn't checked, so the report says it.
func TestTroubleshootingReportSaysWhenMasirIsOff(t *testing.T) {
	const off = "Masir is off, so its connection wasn't checked."
	for name, results := range map[string]map[string]doctor.Result{"healthy": offResults, "broken": brokenResults} {
		for _, on := range []bool{false, true} {
			a := newTestApp(ukServers())
			if on {
				connect(a)
			}
			useChecks(t, fakeChecks(results)...)
			openChecks(t, a)
			if report := a.checks.report(a.version); strings.Contains(report, off) == on {
				t.Errorf("%s, on %v:\n%s", name, on, report)
			}
		}
	}
}

// The verdict and both buttons stay in place, however much there is to read between them.
func TestTroubleshootingLayout(t *testing.T) {
	for name, results := range map[string]map[string]doctor.Result{"healthy": nil, "off": offResults, "broken": brokenResults} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			useChecks(t, fakeChecks(results)...)
			tt := openChecks(t, a)
			list, ok := tt.Find("Troubleshooting results")
			if !ok {
				t.Fatal("no results")
			}
			verdict, ok := tt.Find("Result")
			if !ok || verdict.Y < list.Y {
				t.Fatalf("verdict at %v, results at %v", verdict, list)
			}
			copyBtn, ok1 := tt.Find("Copy Report")
			again, ok2 := tt.Find("Check Again")
			if !ok1 || !ok2 {
				t.Fatal("missing a footer button")
			}
			if copyBtn.Y < list.Y+list.H || again.Y+again.H > troubleshootingHeight-pageInset+0.5 {
				t.Errorf("footer %v/%v overlaps the results %v or leaves the window", copyBtn, again, list)
			}
			if abs32(copyBtn.W-again.W) > 0.5 || again.X+again.W > panelWidth-pageInset+0.5 {
				t.Errorf("the buttons don't share the row: %v and %v", copyBtn, again)
			}
			for _, c := range a.checks.checks {
				row, ok := tt.Find(c.Title + " check")
				if ok && (row.X < pageInset || row.X+row.W > panelWidth-pageInset+0.5) {
					t.Errorf("%s runs out of its card: %v", c.Title, row)
				}
			}
			if a.restHeight() != troubleshootingHeight {
				t.Errorf("the panel rests at %v, want %v", a.restHeight(), troubleshootingHeight)
			}
		})
	}
}

// A result changes its own row and the progress, not the whole page.
func TestCheckResultRebuildsOnlyItsRow(t *testing.T) {
	a := newTestApp(ukServers())
	checks := fakeChecks(nil)
	for i := range checks {
		checks[i].Run = func(ctx context.Context, _ doctor.Env) doctor.Result { <-ctx.Done(); return doctor.Result{} }
	}
	useChecks(t, checks...)
	q := queued(a)
	tt := openChecks(t, a)
	made := tt.Stats().Made
	a.checks.results[3] = &doctor.Result{State: doctor.OK, Summary: "v1"}
	a.checks.done++
	bump(a.uiChecks)
	tt.Frame()
	if n := tt.Stats().Made - made; n == 0 || n > 8 {
		t.Errorf("one result made %d nodes, want one row's", n)
	}
	a.goBack()
	q.work.Wait()
}

func troubleshootingSnapshot(on bool, results map[string]doctor.Result) func(*app, *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		a.cli, a.cliChecked = cliStatus{installed: true}, true
		if on {
			connect(a)
		}
		troubleshootChecks = func() []doctor.Check { return fakeChecks(results) }
		tt.Resize(panelWidth, troubleshootingHeight)
		tt.Frame()
		a.openTroubleshooting()
	}
}

func troubleshootingScrollToEnd(tt *ui.Tester) {
	tt.Advance(time.Second)
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: troubleshootingHeight / 2}, 0, 2000)
	tt.Advance(time.Second)
}

func troubleshootingRunningSnapshot(a *app, tt *ui.Tester) {
	troubleshootingSnapshot(true, brokenResults)(a, tt)
	st := &a.checks
	st.run++
	st.running, st.done = true, 7
	clear(st.results[7:])
	bump(a.uiChecks)
}

func settingsTroubleshootingSnapshot(a *app, tt *ui.Tester) {
	tt.Resize(panelWidth, settingsHeight)
	tt.Frame()
	a.openPage(settingsPath)
	tt.Advance(time.Second)
	for range 40 {
		if r, ok := tt.Find("Check for Problems"); ok && r.Y < settingsHeight/2 {
			return
		}
		tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 40)
		tt.Advance(200 * time.Millisecond)
	}
}

func connectionErrorSnapshot(a *app, _ *ui.Tester) {
	a.status.Settings.Power = true
	a.status.LastError = "failed to start Xray: listen tcp 127.0.0.1:7890: bind: address already in use"
	a.status.Settings.Fallback = pb.Fallback_FALLBACK_PROXY
	a.refreshUI()
}

// A check about another program, as Tailscale's DNS, has a row only where that
// program runs: elsewhere all it could say is that it isn't there.
func TestTroubleshootingListsTailscaleOnlyWhereItRuns(t *testing.T) {
	for _, running := range []bool{false, true} {
		a := newTestApp(ukServers())
		connect(a)
		rest := fakeChecks(nil)
		tailscale := doctor.Check{ID: "tailscale-dns", Title: "Tailscale DNS", Group: "Network",
			Present: func() bool { return running },
			Run: func(context.Context, doctor.Env) doctor.Result {
				return doctor.Result{State: doctor.OK, Detail: "Tailscale's DNS answers.", Summary: "answers"}
			}}
		// Among the others, as the real list has it.
		useChecks(t, slices.Insert(slices.Clone(rest), len(rest)-1, tailscale)...)
		tt := openChecks(t, a)
		st := &a.checks
		if st.running || st.done != len(st.checks) || len(st.results) != len(st.checks) {
			t.Fatalf("Tailscale running %v: %d of %d done, running %v", running, st.done, len(st.checks), st.running)
		}
		if listed := len(st.checks) == len(rest)+1; listed != running {
			t.Errorf("Tailscale running %v: %d checks beside the %d others", running, len(st.checks)-len(rest), len(rest))
		}
		if shown := tt.HasText("Tailscale DNS"); shown != running {
			t.Errorf("Tailscale running %v: its row shows %v in %q", running, shown, tt.Texts())
		}
		if said := strings.Contains(st.report(a.version), "Tailscale DNS"); said != running {
			t.Errorf("Tailscale running %v: the report names it %v", running, said)
		}
		if !tt.HasText("No problems found") {
			t.Errorf("Tailscale running %v: no verdict in %q", running, tt.Texts())
		}
		// Each result is its own check's, with the list a row longer or not.
		for i, c := range st.checks {
			if want := c.Title + " is fine."; c.ID != "tailscale-dns" && st.results[i].Detail != want {
				t.Errorf("Tailscale running %v: %s got %q", running, c.ID, st.results[i].Detail)
			}
		}
	}
}
