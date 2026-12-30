package doctor

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const rawError = "raw-error-text"

// brokenSeams makes every probe fail with an error that is easy to recognize.
func brokenSeams(t *testing.T) {
	t.Helper()
	seams(t)
	raw := errors.New(rawError)
	listen = func(string, string) (net.Listener, error) { return nil, raw }
	lookupHost = func(context.Context, string) ([]string, error) { return nil, raw }
	probeProxy = func(context.Context, string) (int, time.Duration, error) { return 0, 0, raw }
	queryDNS = func(context.Context, string, string) error { return raw }
	tailscaleUp = func() bool { return true }
	tailscaleDNSEnabled = func(context.Context) (bool, bool) { return true, true }
	configDir = func() (string, error) { return "", nil }
	readFile = func(string) ([]byte, error) { return []byte(`{"rules":[{"tag":123}]}`), nil }
}

func wordingEnvs(client Client) []Env {
	on := Env{Client: client, ClientVersion: "0.2.0", DaemonRunning: true, DaemonVersion: "0.1.9", Power: true,
		XrayRunning: true, TunRunning: true, TunGateway: "203.0.113.7/24", ProxyAddress: "127.0.0.1:10808", LastError: rawError}
	noXray, unknown, idle, same := on, on, on, on
	noXray.XrayRunning = false
	unknown.StatusError = rawError
	idle.Power, idle.XrayRunning, idle.TunRunning = false, false, false
	same.DaemonVersion, same.LastError = "0.2.0", ""
	return []Env{{Client: client}, on, noXray, unknown, idle, same}
}

var (
	quotedCode = regexp.MustCompile("`[^`]*`")
	domainLike = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b`)
)

// checkAppWords fails when a result talks to someone at a prompt, or quotes an error.
func checkAppWords(t *testing.T, id string, r Result) {
	t.Helper()
	for _, cliOnly := range []string{"masir connect", "masir disconnect", "masir update", "masir settings", "masir status", "masir version"} {
		if strings.Contains(r.Fix, cliOnly) {
			t.Errorf("%s: the app can do this without %q: %q", id, cliOnly, r.Fix)
		}
	}
	prose := strings.ToLower(quotedCode.ReplaceAllString(r.Detail+" "+r.Summary+" "+r.Fix, ""))
	for _, jargon := range []string{"command line", "daemon", "resolver", "rerun", "bind"} {
		if strings.Contains(prose, jargon) {
			t.Errorf("%s: %q in the app's words: %q / %q", id, jargon, r.Detail, r.Fix)
		}
	}
	if strings.Contains(r.Detail, rawError) {
		t.Errorf("%s: the raw error belongs in Cause: %q", id, r.Detail)
	}
	if strings.Contains(r.Detail, "`") {
		t.Errorf("%s: code quotes in what the app shows as prose: %q", id, r.Detail)
	}
	for _, name := range domainLike.FindAllString(r.Detail+" "+r.Fix, -1) {
		if !slices.Contains(OwnNames, name) {
			t.Errorf("%s: a copied report hides %q, which isn't in OwnNames", id, name)
		}
	}
	if (r.State == Fail || r.State == Warn) && r.Fix == "" {
		t.Errorf("%s: %v without advice", id, r.State)
	}
}

func TestAppWording(t *testing.T) {
	brokenSeams(t)
	for i, env := range wordingEnvs(App) {
		for _, c := range baseChecks() {
			r := c.Run(context.Background(), env)
			if r.Detail == "" {
				t.Errorf("%s says nothing in env %d", c.ID, i)
			}
			checkAppWords(t, c.ID, r)
		}
	}
	probeProxy = func(context.Context, string) (int, time.Duration, error) { return 403, 0, nil }
	checkAppWords(t, "proxy-reach", checkProxyReach(context.Background(), wordingEnvs(App)[1]))
	probeProxy = func(context.Context, string) (int, time.Duration, error) { return 0, 0, errors.New(rawError) }
	// A failure the app describes keeps its raw error for the report.
	on := wordingEnvs(App)[1]
	for name, r := range map[string]Result{
		"daemon-error": checkDaemonError(context.Background(), on),
		"proxy-reach":  checkProxyReach(context.Background(), on),
		"dns":          checkDNS(context.Background(), on),
		"local-dns":    checkLocalDNS(context.Background(), on),
	} {
		if r.State == OK || r.Cause != rawError {
			t.Errorf("%s = %+v, want the raw error as its cause", name, r)
		}
	}
}

func TestVersionWordingFollowsTheClient(t *testing.T) {
	env := Env{DaemonRunning: true, ClientVersion: "0.2.0", DaemonVersion: "0.1.9"}
	cli := checkVersions(context.Background(), env)
	if cli.State != Warn || cli.Detail != "The command line is 0.2.0, the daemon is 0.1.9: the install is half updated." || !slices.Contains(Commands(cli.Fix), "masir update") {
		t.Errorf("CLI = %+v", cli)
	}
	env.Client = App
	app := checkVersions(context.Background(), env)
	if app.State != Warn || !strings.HasPrefix(app.Detail, "The app is 0.2.0 but its background service is 0.1.9") || !strings.Contains(app.Fix, "Settings") {
		t.Errorf("app = %+v", app)
	}
	// The app's bundle may carry its version with a v.
	env.ClientVersion, env.DaemonVersion = "v0.2.0", "0.2.0"
	if r := checkVersions(context.Background(), env); r.State != OK {
		t.Errorf("same version = %+v", r)
	}
}

func TestDaemonErrorGivesTheAppGuidance(t *testing.T) {
	env := Env{Client: App, DaemonRunning: true, Power: true, LastError: "listen tcp 127.0.0.1:7890: bind: address already in use"}
	r := checkDaemonError(context.Background(), env)
	if r.State != Fail || !strings.Contains(r.Detail, "couldn't connect") || !strings.Contains(r.Fix, "That port is busy") {
		t.Errorf("not running = %+v", r)
	}
	env.XrayRunning = true
	if r = checkDaemonError(context.Background(), env); !strings.Contains(r.Detail, "couldn't apply") {
		t.Errorf("still running = %+v", r)
	}
	env.XrayRunning, env.Power = false, false
	if r = checkDaemonError(context.Background(), env); r.State != Warn || !strings.Contains(r.Detail, "off now") {
		t.Errorf("idle = %+v", r)
	}
}

func TestChecksForTitles(t *testing.T) {
	cli, app := ChecksFor(CLI), ChecksFor(App)
	if len(cli) != len(app) || len(cli) != len(Checks()) {
		t.Fatal("the app and the command line run different checks")
	}
	for i := range app {
		if app[i].ID != cli[i].ID || cli[i].Title != Checks()[i].Title {
			t.Errorf("check %d differs: %q, %q", i, cli[i].Title, app[i].Title)
		}
		if appTitles[app[i].ID] == "" || app[i].Title != appTitles[app[i].ID] {
			t.Errorf("%s has no title in the app's words", app[i].ID)
		}
	}
}

// Tailscale's check is the one about another program: it is present where
// Tailscale runs, and the rest always are.
func TestPresentLeavesOutWhatDoesNotRunHere(t *testing.T) {
	seams(t)
	ids := func(checks []Check) (ids []string) {
		for _, c := range checks {
			ids = append(ids, c.ID)
		}
		return ids
	}
	all := ids(Checks())
	tailscaleUp = func() bool { return true }
	if got := ids(Present(Checks())); !slices.Equal(got, all) {
		t.Errorf("with Tailscale running: %v, want %v", got, all)
	}
	tailscaleUp = func() bool { return false }
	want := slices.DeleteFunc(slices.Clone(all), func(id string) bool { return id == "tailscale-dns" })
	if got := ids(Present(Checks())); !slices.Equal(got, want) {
		t.Errorf("without Tailscale: %v, want %v", got, want)
	}
	// The command line still says that it isn't running.
	if !slices.Contains(ids(ChecksFor(CLI)), "tailscale-dns") {
		t.Error("the command line lost the Tailscale DNS check")
	}
}

func TestCommands(t *testing.T) {
	for fix, want := range map[string][]string{
		"":                             nil,
		"Turn it off and on again.":    nil,
		"In the `adm` or `wheel` one.": nil,
		"Run `masir daemon label`.":    {"masir daemon label"},
		"`masir disconnect` then `masir connect`, `masir disconnect`": {"masir disconnect", "masir connect"},
		"An unclosed `masir connect":                                  nil,
	} {
		if got := Commands(fix); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", fix, got, want)
		}
	}
}

// A check that crashes keeps its panic out of the app's words, and in the cause.
func TestCrashedCheckInTheApp(t *testing.T) {
	c := Check{ID: "boom", Run: func(context.Context, Env) Result { panic(rawError) }}
	r := safeRun(context.Background(), c, Env{Client: App})
	if r.State != Fail || r.Cause != rawError {
		t.Fatalf("crash = %+v", r)
	}
	checkAppWords(t, c.ID, r)
	if r = safeRun(context.Background(), c, Env{}); r.Detail != "This check crashed: "+rawError+"." || !strings.Contains(r.Fix, "masir version") {
		t.Fatalf("CLI crash = %+v", r)
	}
}
