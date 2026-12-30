package main

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// troubleshoot.go runs the checks of the Troubleshooting page, the same ones as
// `masir doctor`, and writes their report. troubleshoot_view.go draws the page.

// checkState is one run of the checks. The page shows the last one; a run that was
// left or replaced has another number, and what it still sends is dropped.
type checkState struct {
	run     uint64
	cancel  context.CancelFunc
	running bool
	checks  []doctor.Check
	results []*doctor.Result // by check; nil until it lands
	done    int
	env     doctor.Env
	at      time.Time // when the run ended
	keep    bool      // coming back shows the last run instead of a new one
}

// checkCallTimeout bounds what the run asks the daemon. A daemon that doesn't
// answer is a finding of its own, and the person is waiting for it.
const checkCallTimeout = 5 * time.Second

// Tests replace these, so they never look at the machine they run on.
var (
	troubleshootChecks    = func() []doctor.Check { return doctor.ChecksFor(doctor.App) }
	troubleshootConfigDir = paths.ConfigDirNoCreate
)

// openTroubleshooting shows the page, which runs the checks as it opens. The page it was
// opened from is part of its place in the history, so each visit keeps its own.
func (a *app) openTroubleshooting() {
	a.checks.keep = false
	a.openLocation(string(troubleshootingPath) + "?from=" + string(a.path))
}

// enterTroubleshooting checks again whenever the page shows, except on the way back from
// the logs: they were opened to make sense of these results.
func (a *app) enterTroubleshooting() {
	if a.checks.keep {
		a.checks.keep = false
		return
	}
	a.runChecks()
}

// openCheckSettings goes to Settings from a check's advice: back to it when the page
// was opened there, so the history doesn't hold it twice.
func (a *app) openCheckSettings() {
	if a.router.Query("from") == string(settingsPath) && a.router.CanGoBack() {
		a.goBack()
		return
	}
	a.openPage(settingsPath)
}

// runChecks starts the checks over. They only read, and take a few seconds, so they
// run off the main thread and their results show as they land.
func (a *app) runChecks() {
	a.stopChecks()
	st := &a.checks
	run := st.run
	ctx, cancel := context.WithCancel(context.Background())
	// A check about another program is listed only where that program runs. Finding
	// that out asks the system, so the rest show at once and it joins them from the run.
	all := troubleshootChecks()
	checks := slices.DeleteFunc(slices.Clone(all), func(c doctor.Check) bool { return c.Present != nil })
	st.cancel, st.running, st.done = cancel, true, 0
	st.checks, st.results = checks, make([]*doctor.Result, len(checks))
	st.env, st.at = doctor.Env{}, time.Time{}
	bump(a.uiChecks)

	d, alive := a.d, daemonAlive
	src := doctor.Source{
		Client:  doctor.App,
		Version: a.version,
		// Only a daemon that already answers: a check must never start one.
		Daemon:  func() (pb.DaemonServiceClient, bool) { return d, alive() },
		Timeout: checkCallTimeout,
		// The app's connection lives as long as the app, and may be waiting to
		// retry a daemon that has restarted since.
		CallOptions: []grpc.CallOption{grpc.WaitForReady(true)},
		ConfigDir:   troubleshootConfigDir,
	}
	// current applies a change on the main thread, unless the run is over by then.
	current := func(fn func()) {
		a.post(func() {
			if st.run == run {
				fn()
				bump(a.uiChecks)
			}
		})
	}
	a.async(func() {
		defer cancel()
		if present := doctor.Present(all); len(present) != len(checks) {
			checks = present
			current(func() { st.checks, st.results = present, make([]*doctor.Result, len(present)) })
		}
		env := doctor.Gather(ctx, src)
		if ctx.Err() != nil {
			return
		}
		current(func() { st.env = env })
		doctor.RunChecks(ctx, checks, env, func(i int, r doctor.Result) {
			current(func() {
				st.results[i] = &r
				st.done++
			})
		})
		current(func() { st.running, st.at = false, nowTime() })
	})
}

// stopChecks ends the run, if there is one, and disowns what it still sends.
func (a *app) stopChecks() {
	st := &a.checks
	st.run++
	st.running = false
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
}

// count is how many results came out as state.
func (st *checkState) count(state doctor.State) int {
	n := 0
	for _, r := range st.results {
		if r != nil && r.State == state {
			n++
		}
	}
	return n
}

// verdict is what the whole run says, and what to make of it.
func (st *checkState) verdict() (title, hint string) {
	problems, warnings := st.count(doctor.Fail), st.count(doctor.Warn)
	switch {
	case problems > 0:
		title, hint = plural(problems, "problem")+" found", "See what to do below."
		if warnings > 0 {
			hint = "And " + plural(warnings, "more thing") + " to look at. See what to do below."
		}
	case warnings > 0:
		title, hint = plural(warnings, "thing")+" to look at", "See what to do below."
	case st.count(doctor.OK) == 0:
		title, hint = "Nothing could be checked", "Try again in a moment."
	default:
		title, hint = "No problems found", "Masir and this device's network look fine."
	}
	if st.off() {
		if problems+warnings == 0 {
			return title, checkedOff + " Turn it on and check again."
		}
		return title, hint + " " + checkedOff
	}
	return title, hint
}

// checkedOff is what a run can't tell while Masir is off.
const checkedOff = "Masir is off, so its connection wasn't checked."

func (st *checkState) off() bool {
	return st.env.StatusError == "" && st.env.DaemonRunning && !st.env.Power && !st.env.AlwaysOnProxy
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// report is the run as text, to paste when asking for help. Every line that can hold
// something the daemon, a server or the system said is redacted: no addresses, links,
// credentials or paths leave with it. Only the names the checks wrote themselves stay.
func (st *checkState) report(version string) string {
	var b strings.Builder
	known := func(v string) string {
		if v == "" {
			return "unknown"
		}
		return versionLabel(v)
	}
	title, _ := st.verdict()
	fmt.Fprintf(&b, "Masir troubleshooting report: %s\n", title)
	if st.off() {
		b.WriteString(checkedOff + "\n")
	}
	fmt.Fprintf(&b, "%s · %s/%s\n", st.at.UTC().Format("2006-01-02 15:04 UTC"), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "App %s · background service %s · Xray %s\n\n", versionLabel(version), known(st.env.DaemonVersion), known(st.env.XrayVersion))
	for i, c := range st.checks {
		r := st.results[i]
		if r == nil {
			continue
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", r.State, c.Title, redactOwn(r.Detail))
		if r.Cause != "" {
			fmt.Fprintf(&b, "    Cause: %s\n", redactLine(r.Cause))
		}
		if r.Fix != "" && r.State != doctor.Skip {
			fmt.Fprintf(&b, "    Advice: %s\n", redactAdvice(r.Fix))
		}
	}
	return b.String()
}

func redactLine(s string) string {
	return strings.Join(strings.Fields(diagnostics.RedactToShare(s)), " ")
}

var ownName = func() *regexp.Regexp {
	names := make([]string, len(doctor.OwnNames))
	for i, name := range doctor.OwnNames {
		names[i] = regexp.QuoteMeta(name)
	}
	return regexp.MustCompile(`(^|\s)(` + strings.Join(names, "|") + `)([.,:;)]?(?:\s|$))`)
}()

// redactOwn is redactLine for what the checks wrote, which keeps the names in
// doctor.OwnNames. Each stands behind a private character meanwhile, so that redaction
// still sees the whole text: inside a path, a link or a quote it goes with the rest.
func redactOwn(s string) string {
	const first = '\uE000'
	s = ownName.ReplaceAllStringFunc(s, func(m string) string {
		p := ownName.FindStringSubmatch(m)
		return p[1] + string(first+rune(slices.Index(doctor.OwnNames, p[2]))) + p[3]
	})
	s = redactLine(s)
	for i, name := range doctor.OwnNames {
		s = strings.ReplaceAll(s, string(first+rune(i)), name)
	}
	return s
}

// redactAdvice keeps the commands advice quotes, which the checks wrote themselves;
// redaction would take them for quoted names.
func redactAdvice(fix string) string {
	parts := strings.Split(fix, "`")
	if len(parts)%2 == 0 {
		return redactOwn(fix) // an unclosed quote: nothing in it is known to be a command
	}
	for i := 0; i < len(parts); i += 2 {
		// Redaction trims, and the spaces around a command are the sentence's own.
		text := parts[i]
		body := strings.TrimSpace(text)
		if body == "" {
			continue
		}
		at := strings.Index(text, body)
		parts[i] = text[:at] + redactOwn(body) + text[at+len(body):]
	}
	return strings.Join(parts, "`")
}
