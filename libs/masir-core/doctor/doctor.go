// Package doctor runs read-only health checks on a masir installation and its
// network path, and says what to do about what it finds. It never changes
// anything: every check inspects, and every problem carries advice.
//
// The command line and the desktop app share it. Each calls Gather with its own
// version and way to the daemon, and gets the results in its own words.
//
// The checks are split in two: portable ones that work the same on every OS, and
// per-platform ones that only the OS in question can answer. Checks that do not
// apply report Skip with a reason instead of guessing.
package doctor

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// State is how a check came out.
type State int

const (
	OK State = iota
	Warn
	Fail
	Skip
)

func (s State) String() string {
	switch s {
	case OK:
		return "OK"
	case Warn:
		return "WARN"
	case Fail:
		return "FAIL"
	default:
		return "SKIP"
	}
}

// Result is one check's outcome.
type Result struct {
	State  State
	Detail string // what was found
	// Summary is the short form of Detail for a row that needs no action, so a
	// clean report stays skimmable. The human view falls back to Detail when it
	// is empty.
	Summary string
	Fix     string // what to do about it, when something is wrong
	// Cause is the raw error behind Detail when Detail does not quote it, as it
	// does not for the app. It may hold addresses: redact it before showing it.
	Cause string
}

// Check is a single health test.
type Check struct {
	ID    string
	Title string
	Group string // "Connection", "Network", "System"; the CLI groups by it
	Run   func(ctx context.Context, env Env) Result
	// Present, when set, says whether the program the check is about runs on this
	// device. Where it doesn't, the check has only that to say: the command line
	// prints it, and the app leaves the row out (Present). It looks at the system,
	// so it is not for the main thread.
	Present func() bool
}

// Env is the state the program that asks already knows; Gather reads it. Checks
// never talk to the daemon themselves: the caller passes what it saw, so the
// checks stay testable.
type Env struct {
	Client        Client // who asks, which decides the wording
	ClientVersion string
	DaemonRunning bool
	DaemonVersion string
	XrayVersion   string
	XrayRunning   bool
	TunRunning    bool
	Power         bool // masir is connected (not idle)
	AlwaysOnProxy bool // Xray runs even while masir is off
	StatusError   string
	LastError     string
	ProxyAddress  string
	TunGateway    string
	LatestVersion string
	// XrayStarts are the times the daemon recorded an Xray start, from its log
	// history. An empty slice with LogsError empty means the history had none.
	XrayStarts []time.Time
	LogsError  string
}

// Report pairs a check with its result.
type Report struct {
	ID    string
	Title string
	Group string
	Result
}

// Checks returns the checks for this platform: the portable ones first, then
// the ones only a specific OS can answer.
func Checks() []Check {
	return append(baseChecks(), platformChecks()...)
}

// TunnelRoutes returns the checks that say whether the tunnel, once it is up, has the
// machine's traffic and leaves alone the connections that came in. They are quick and send
// nothing, so connecting runs them too. Only Linux and FreeBSD have any.
func TunnelRoutes() []Check {
	return slices.DeleteFunc(Checks(), func(c Check) bool { return c.ID != "default-route" && c.ID != "inbound" })
}

// checkTimeout bounds one check; a var so tests can shorten it.
var checkTimeout = 3 * time.Second

// runGrace is how long Run waits past checkTimeout for a check that ignores its
// context to return. A check that never returns is reported as skipped, not
// failed: running slow says nothing about the machine being diagnosed.
var runGrace = 500 * time.Millisecond

// registry is Checks; tests replace it to inject failing checks.
var registry = Checks

// Run executes every check concurrently and returns reports in registration
// order. Each check gets its own deadline, so a probe that takes the full
// timeout returns the Warn or Skip it was written to return instead of being
// cut off by another check running slow. A check that ignores its context
// cannot hang the command either: it is reported as skipped once the run's
// grace period is over.
func Run(ctx context.Context, env Env) []Report {
	return RunChecks(ctx, registry(), env, nil)
}

// RunChecks is Run over an explicit check list. done, when not nil, receives
// each result as it lands, with the check's index in checks, so a caller can fill
// a live view while slower checks continue. Calls to done are serialized.
func RunChecks(ctx context.Context, checks []Check, env Env, done func(index int, result Result)) []Report {
	// Workers may outlive RunChecks after cancellation or the grace period. Capture
	// the configuration before starting them so they never read a restored seam.
	timeout := checkTimeout
	reports := make([]Report, len(checks))
	type outcome struct {
		index  int
		result Result
	}
	results := make(chan outcome, len(checks))

	for i, c := range checks {
		go func(i int, c Check) {
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			results <- outcome{i, safeRun(cctx, c, env)}
		}(i, c)
	}

	seen := make([]bool, len(checks))
	record := func(o outcome) {
		seen[o.index] = true
		reports[o.index] = Report{ID: checks[o.index].ID, Title: checks[o.index].Title, Group: checks[o.index].Group, Result: o.result}
		if done != nil {
			done(o.index, o.result)
		}
	}
	// drain takes results that arrived at the deadline but have not been read yet.
	drain := func() {
		for {
			select {
			case o := <-results:
				record(o)
			default:
				return
			}
		}
	}
	giveUp := func(detail string) []Report {
		for i, c := range checks {
			if seen[i] {
				continue
			}
			result := Result{
				State:  Skip,
				Detail: detail,
				Fix:    env.reportIt(),
			}
			reports[i] = Report{ID: c.ID, Title: c.Title, Group: c.Group, Result: result}
			if done != nil {
				done(i, result)
			}
		}
		return reports
	}

	grace := time.NewTimer(timeout + runGrace)
	defer grace.Stop()
	for range checks {
		select {
		case o := <-results:
			record(o)
		case <-ctx.Done():
			drain()
			return giveUp("The run was cancelled, so this check has no result.")
		case <-grace.C:
			drain()
			return giveUp(fmt.Sprintf("This check did not finish within %s; its result is unknown.", timeout))
		}
	}
	return reports
}

// safeRun turns a panicking check into a failed result instead of a crashed
// command.
func safeRun(ctx context.Context, c Check, env Env) (result Result) {
	defer func() {
		if r := recover(); r != nil {
			result = Result{
				State:  Fail,
				Detail: fmt.Sprintf("This check crashed: %v.", r),
				Fix:    env.reportIt(),
			}
			if env.Client == App {
				result.Detail, result.Cause = "This check stopped unexpectedly.", fmt.Sprint(r)
			}
		}
	}()
	return c.Run(ctx, env)
}

func (e Env) reportIt() string {
	return e.words("Please report it with `masir version` output.", "Please report it, with a copy of this report.")
}

// Worst is the severity a summary should report: Fail beats Warn beats OK.
// Skip never counts.
func Worst(reports []Report) State {
	worst := OK
	for _, r := range reports {
		switch r.State {
		case Fail:
			return Fail
		case Warn:
			worst = Warn
		}
	}
	return worst
}
