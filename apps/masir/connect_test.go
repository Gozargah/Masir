package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// connectDaemon keeps the state a connect changes, and what it was asked, in order.
type connectDaemon struct {
	pb.DaemonServiceClient
	st       *pb.Status
	calls    []string
	seconds  uint32
	startErr error
	endErr   error
	noNet    bool   // direct internet fails
	noNames  bool   // names don't resolve in the tunnel, though the probes work
	id       string // of the trial; empty: t1
}

func (f *connectDaemon) trialID() string {
	if f.id == "" {
		return "t1"
	}
	return f.id
}

func (f *connectDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: f.st}, nil
}

func (f *connectDaemon) set(on, tun bool) {
	f.st.XrayRunning, f.st.ProxyRunning, f.st.TunRunning = on, on, on && tun
	f.st.Settings.Power, f.st.Settings.Tun = on, tun
}

func (f *connectDaemon) SetPower(_ context.Context, r *pb.SetPowerRequest, _ ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	f.calls = append(f.calls, "power")
	f.set(r.On, f.st.Settings.Tun)
	return &pb.SetPowerResponse{}, nil
}

func (f *connectDaemon) SetTunEnabled(_ context.Context, r *pb.SetTunEnabledRequest, _ ...grpc.CallOption) (*pb.SetTunEnabledResponse, error) {
	f.calls = append(f.calls, "tun")
	f.set(true, r.Enabled)
	return &pb.SetTunEnabledResponse{}, nil
}

func (f *connectDaemon) StartTunTrial(_ context.Context, r *pb.StartTunTrialRequest, _ ...grpc.CallOption) (*pb.StartTunTrialResponse, error) {
	f.calls, f.seconds = append(f.calls, "try"), r.Seconds
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.st.TunRunning {
		return &pb.StartTunTrialResponse{}, nil
	}
	f.set(true, true)
	f.st.TunTrialEndsAtMs = time.Now().Add(time.Duration(r.Seconds) * time.Second).UnixMilli()
	return &pb.StartTunTrialResponse{TrialId: "t1"}, nil
}

func (f *connectDaemon) EndTunTrial(ctx context.Context, r *pb.EndTunTrialRequest, _ ...grpc.CallOption) (*pb.EndTunTrialResponse, error) {
	if r.TrialId != f.trialID() || ctx.Err() != nil {
		return nil, errors.New("ended with the wrong id, or too late")
	}
	call := "back"
	if r.Keep {
		call = "keep"
	}
	f.calls = append(f.calls, call)
	f.st.TunTrialEndsAtMs = 0
	if !r.Keep || f.endErr != nil {
		f.set(false, false)
	}
	return &pb.EndTunTrialResponse{}, f.endErr
}

func (f *connectDaemon) TestLatency(context.Context, *pb.TestLatencyRequest, ...grpc.CallOption) (*pb.TestLatencyResponse, error) {
	if f.noNet {
		return &pb.TestLatencyResponse{Error: "timeout"}, nil
	}
	return &pb.TestLatencyResponse{LatencyMs: 5}, nil
}

// session is where the person sits.
type session struct {
	remote, terminal bool
	answer           func(ctx context.Context, validate func(string) error) (string, error)
	path             replies // nil: can't be known
}

type fakeReplies struct {
	ok    bool
	order *[]string
}

func (f fakeReplies) tunnelUp()   { *f.order = append(*f.order, "tunnel up") }
func (f fakeReplies) reach() bool { *f.order = append(*f.order, "reach"); return f.ok }

func setupConnect(t *testing.T, s session) *connectDaemon {
	t.Helper()
	home := t.TempDir()
	for _, env := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(env, home)
	}
	// No proxy is selected: the probe of one needs a whole subscription, and is not the point.
	f := &connectDaemon{st: &pb.Status{Privileged: true, ProxyAddress: "127.0.0.1:7890", Settings: &pb.Settings{}}}
	client, alive, dialed, remote, tty, ask, code, watch, names := cachedClient, daemonAliveFn, daemonDial, remoteSession, interactiveFn, askCode, trialCode, watchReplies, namesResolve
	t.Cleanup(func() {
		cachedClient, daemonAliveFn, daemonDial, remoteSession, interactiveFn, askCode, trialCode, watchReplies, namesResolve = client, alive, dialed, remote, tty, ask, code, watch, names
	})
	cachedClient = f
	daemonAliveFn = func() bool { return true }
	daemonDial = func() (pb.DaemonServiceClient, error) { return f, nil }
	remoteSession = func() bool { return s.remote }
	interactiveFn = func() bool { return s.terminal }
	namesResolve = func(context.Context) bool { return !f.noNet && !f.noNames }
	trialCode = func() string { return "482" }
	askCode = func(ctx context.Context, msg string, validate func(string) error) (string, error) {
		if s.answer == nil {
			t.Error("asked for a code")
			return "", ui.ErrCancel
		}
		if !strings.Contains(msg, "482") {
			t.Errorf("the question %q doesn't show the code", msg)
		}
		f.calls = append(f.calls, "ask")
		return s.answer(ctx, validate)
	}
	watchReplies = func() (replies, bool) {
		if r, ok := s.path.(fakeReplies); ok {
			r.order = &f.calls
			return r, true
		}
		return nil, false
	}
	return f
}

// connect runs the command as the shell would, and returns its output and exit status.
func connect(t *testing.T, argv ...string) (string, int) {
	t.Helper()
	return runCLI(t, append([]string{"connect"}, argv...)...)
}

func runCLI(t *testing.T, argv ...string) (string, int) {
	t.Helper()
	old := exitStatus
	t.Cleanup(func() { exitStatus = old })
	exitStatus = 0
	out, err := captureCommandOutput(t, func() error {
		return executeCLI(context.Background(), argv)
	})
	if err != nil {
		exitStatus = 1
	}
	return out, exitStatus
}

func typeCode(context.Context, func(string) error) (string, error) { return "482", nil }

func noAnswer(ctx context.Context, _ func(string) error) (string, error) {
	<-ctx.Done()
	return "", ui.ErrCancel
}

func TestConnect(t *testing.T) {
	works, cut := fakeReplies{ok: true}, fakeReplies{ok: false}
	for name, c := range map[string]struct {
		session session
		noNet   bool
		argv    []string
		calls   string
		exit    int
		on      bool
		says    []string
		quiet   []string
	}{
		"local": {
			calls: "power tun", on: true, says: []string{"Connected in TUN mode", "Online."}, quiet: []string{"remote session"}},
		"local, offline: stays on and says so": {
			noNet: true,
			calls: "power tun", on: true, exit: exitNoConnectivity, says: []string{"No connectivity", "masir stays on: the tunnel is up", "masir disconnect"}},
		"local, offline, proxy mode": {
			noNet: true, argv: []string{"--proxy"},
			calls: "power tun", on: true, exit: exitNoConnectivity, says: []string{"the proxy on 127.0.0.1:7890 is up"}, quiet: []string{"the tunnel is up"}},
		"local, offline, not checked": {
			noNet: true, argv: []string{"--no-check"},
			calls: "power tun", on: true, quiet: []string{"Connectivity"}},

		"remote, confirmed": {
			session: session{remote: true, terminal: true, answer: typeCode},
			calls:   "try ask keep", on: true, says: []string{"after 20 seconds", "Confirmed", "Online."}},
		"remote, confirmed, offline": {
			session: session{remote: true, terminal: true, answer: typeCode}, noNet: true,
			calls: "try ask keep", on: true, exit: exitNoConnectivity, says: []string{"masir stays on"}},
		"remote, confirmed, not checked": {
			session: session{remote: true, terminal: true, answer: typeCode}, noNet: true, argv: []string{"--no-check"},
			calls: "try ask keep", on: true, quiet: []string{"Connectivity"}},
		"remote, declined": {
			session: session{remote: true, terminal: true, answer: func(context.Context, func(string) error) (string, error) { return "", ui.ErrCancel }},
			calls:   "try ask back", exit: 130, says: []string{"The tunnel is off, and so is masir."}},
		"remote, the terminal closed": {
			session: session{remote: true, terminal: true, answer: func(context.Context, func(string) error) (string, error) { return "", errors.New("read input: EOF") }},
			calls:   "try ask back", exit: exitRolledBack},
		"remote, --yes": {
			session: session{remote: true, terminal: true}, argv: []string{"--yes"},
			calls: "power tun", on: true, quiet: []string{"remote session"}},
		"remote, --proxy": {
			session: session{remote: true, terminal: true}, argv: []string{"--proxy"},
			calls: "power tun", on: true, quiet: []string{"remote session"}},

		"unattended, works": {
			session: session{remote: true, path: works},
			calls:   "try tunnel up reach keep", on: true, says: []string{"no terminal to ask on", "Online.", "Confirmed"}},
		"unattended, cut off": {
			session: session{remote: true, path: cut},
			calls:   "try tunnel up reach back", exit: exitRolledBack, says: []string{"cut this session off", "The tunnel is off", "masir connect --yes"}},
		"unattended, offline": {
			session: session{remote: true, path: works}, noNet: true,
			calls: "try tunnel up reach back", exit: exitRolledBack, says: []string{"The connection doesn't work, so masir turned the tunnel off again."}},
		"unattended, offline, not checked": {
			session: session{remote: true, path: works}, noNet: true, argv: []string{"--no-check"},
			calls: "try tunnel up reach keep", on: true},
		"unattended, cut off, not checked": {
			session: session{remote: true, path: cut}, argv: []string{"--no-check"},
			calls: "try tunnel up reach back", exit: exitRolledBack},
		"unattended, no way to tell": {
			session: session{remote: true},
			calls:   "", exit: 1, says: []string{"no terminal to ask on", "masir connect --yes", "Nothing was changed."}},
		"unattended, --yes": {
			session: session{remote: true}, argv: []string{"--yes"},
			calls: "power tun", on: true},

		"a wrong number of seconds": {argv: []string{"--confirm-within", "2"}, exit: 1, says: []string{"from 5 to 600"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupConnect(t, c.session)
			f.noNet = c.noNet
			out, code := connect(t, c.argv...)
			if code != c.exit {
				t.Errorf("exit %d, want %d", code, c.exit)
			}
			if got := strings.Join(f.calls, " "); got != c.calls {
				t.Errorf("calls %q, want %q", got, c.calls)
			}
			if f.st.TunRunning != (c.on && !strings.Contains(strings.Join(c.argv, " "), "--proxy")) || f.st.Settings.Power != c.on {
				t.Errorf("left on=%v tunnel=%v", f.st.Settings.Power, f.st.TunRunning)
			}
			flat := strings.Join(strings.Fields(out), " ")
			for _, want := range c.says {
				if !strings.Contains(flat, want) {
					t.Errorf("doesn't say %q", want)
				}
			}
			for _, never := range c.quiet {
				if strings.Contains(flat, never) {
					t.Errorf("says %q", never)
				}
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}

// The code must come from the screen: keys pressed at a frozen terminal arrive even when
// nothing gets back to the person.
func TestOnlyTheCodeConfirms(t *testing.T) {
	setupConnect(t, session{remote: true, terminal: true, answer: func(_ context.Context, validate func(string) error) (string, error) {
		for _, v := range []string{"", "y", "yes", "481", " "} {
			if validate(v) == nil {
				t.Errorf("%q confirms the tunnel", v)
			}
		}
		return "482", validate("482")
	}})
	if out, code := connect(t); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	seen := map[string]bool{}
	for range 50 {
		seen[newTrialCode()] = true
	}
	if len(seen) < 10 {
		t.Fatalf("only %d different codes in 50", len(seen))
	}
}

func TestNoAnswerInTime(t *testing.T) {
	f := setupConnect(t, session{remote: true, terminal: true, answer: noAnswer})
	out, code := connect(t, "--confirm-within", "5")
	if code != exitRolledBack || f.seconds != 5 || strings.Join(f.calls, " ") != "try ask back" {
		t.Fatalf("exit %d after %d seconds, calls %v: %s", code, f.seconds, f.calls, out)
	}
	if !strings.Contains(out, "within 5 seconds") || !strings.Contains(out, "The tunnel is off, and so is masir.") {
		t.Fatalf("it doesn't say what happened: %s", out)
	}
}

// Ctrl-C, or sshd hanging up, ends the command's context. The tunnel has to go all the same.
func TestQuittingDuringATrialTurnsTheTunnelOff(t *testing.T) {
	ctx, quit := context.WithCancel(context.Background())
	old := appCtx
	appCtx = ctx
	t.Cleanup(func() { appCtx = old })
	f := setupConnect(t, session{remote: true, terminal: true, answer: func(ctx context.Context, _ func(string) error) (string, error) {
		quit()
		<-ctx.Done()
		return "", ui.ErrCancel
	}})
	if _, code := connect(t); code != 130 || strings.Join(f.calls, " ") != "try ask back" || f.st.TunRunning {
		t.Fatalf("exit %d, calls %v, tunnel %v", code, f.calls, f.st.TunRunning)
	}
}

func TestATrialTheDaemonEndedFirst(t *testing.T) {
	f := setupConnect(t, session{remote: true, terminal: true, answer: typeCode})
	st, err := status.New(codes.FailedPrecondition, "over").WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "TRIAL_OVER"})
	if err != nil {
		t.Fatal(err)
	}
	f.endErr = st.Err()
	if out, code := connect(t); code != exitRolledBack || !strings.Contains(out, "The trial ended before the tunnel was confirmed") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// A daemon from before trials would turn the tunnel on for good, so it isn't asked to.
func TestAnOlderDaemonIsNotTrustedWithATrial(t *testing.T) {
	f := setupConnect(t, session{remote: true, terminal: true})
	f.startErr = status.Error(codes.Unimplemented, "unknown method StartTunTrial")
	out, code := connect(t)
	if code != 1 || strings.Join(f.calls, " ") != "try" || !strings.Contains(out, "older than this masir") {
		t.Fatalf("exit %d, calls %v: %s", code, f.calls, out)
	}
}

func TestNoTrialWhenTheTunnelIsOnAlready(t *testing.T) {
	f := setupConnect(t, session{remote: true, terminal: true})
	f.set(true, true)
	out, code := connect(t)
	if code != 0 || strings.Join(f.calls, " ") != "try" || strings.Contains(out, "remote session") {
		t.Fatalf("exit %d, calls %v: %s", code, f.calls, out)
	}
}

// The root daemon a connect starts goes on with what is saved. A tunnel saved as on would
// then be up before its trial.
func TestTheDaemonForATrialStartsWithoutASavedTunnel(t *testing.T) {
	f := setupConnect(t, session{})
	f.st.Privileged = false
	f.set(true, false)
	oldStart, oldWait := startElevatedDaemonFn, privilegedWait
	t.Cleanup(func() { startElevatedDaemonFn, privilegedWait = oldStart, oldWait })
	idle := false
	startElevatedDaemonFn = func(_ string, off bool, _ *os.File) error { idle = off; return nil }
	privilegedWait = func(func() bool, time.Duration, string) error { return nil }
	for _, c := range []struct{ tun, trial, idle bool }{{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true}} {
		f.st.Settings.Tun = c.tun
		cachedClient = f
		_ = printed(t, func() { _ = ensurePrivilegedFor("masir needs it.", c.trial) })
		if idle != c.idle {
			t.Errorf("saved tunnel %v, trial %v: idle = %v, want %v", c.tun, c.trial, idle, c.idle)
		}
	}
}

// The probes look names up outside the tunnel, so they work while nothing else on the system
// does. That is not a tunnel to keep unasked.
func TestNamesThatFailInTheTunnel(t *testing.T) {
	f := setupConnect(t, session{})
	f.noNames = true
	if out, code := connect(t); code != exitNoConnectivity || !f.st.TunRunning {
		t.Errorf("exit %d, tunnel %v: %s", code, f.st.TunRunning, out)
	}
	f = setupConnect(t, session{remote: true, path: fakeReplies{ok: true}})
	f.noNames = true
	if out, code := connect(t); code != exitRolledBack || f.st.TunRunning {
		t.Errorf("unattended: exit %d, tunnel %v: %s", code, f.st.TunRunning, out)
	}
	// Without the tunnel nothing goes through it, so nobody asks.
	f = setupConnect(t, session{})
	f.noNames = true
	if out, code := connect(t, "--proxy"); code != 0 {
		t.Errorf("proxy mode: exit %d: %s", code, out)
	}
}

func TestConnectivityFailed(t *testing.T) {
	good, bad, none := probeResult{OK: true}, probeResult{Error: "timeout"}, probeResult{Skipped: "no proxy selected"}
	for _, c := range []struct {
		conn *connectivity
		want bool
	}{
		{&connectivity{Internet: good, Proxy: good}, false},
		{&connectivity{Internet: bad, Proxy: good}, false}, // a filtered network
		{&connectivity{Internet: bad, Proxy: good, NamesFail: true}, true},
		{&connectivity{Internet: good, Proxy: good, NamesFail: true}, true},
		{&connectivity{Internet: good, Proxy: bad}, true},
		{&connectivity{Internet: bad, Proxy: bad}, true},
		{&connectivity{Internet: good, Proxy: none}, false},
		{&connectivity{Internet: bad, Proxy: none}, true},
		{nil, true},
	} {
		if got := c.conn.failed(); got != c.want {
			t.Errorf("%+v: failed = %v, want %v", c.conn, got, c.want)
		}
	}
}

func TestRemoteSession(t *testing.T) {
	atRealSession(t)
	above := sshAbove
	t.Cleanup(func() { sshAbove = above })
	sshAbove = func() (bool, string) { return false, "" } // these tests may run over SSH
	names := []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"}
	for _, n := range names {
		t.Setenv(n, "")
	}
	if remoteSession() != remoteDesktop() {
		t.Error("a local session counts as remote")
	}
	for _, n := range names {
		t.Setenv(n, "x")
		if !remoteSession() {
			t.Errorf("%s doesn't count", n)
		}
		t.Setenv(n, "")
	}
}

// `su -` clears sshd's variables, and the session is as remote as before.
func TestRemoteSessionBehindSu(t *testing.T) {
	atRealSession(t)
	above := sshAbove
	t.Cleanup(func() { sshAbove = above })
	for _, n := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(n, "")
	}
	const from = "192.0.2.7 51000 198.51.100.1 22"
	sshAbove = func() (bool, string) { return true, from }
	if !remoteSession() || sshConnection() != from {
		t.Errorf("remote = %v, connection = %q", remoteSession(), sshConnection())
	}
	t.Setenv("SSH_CONNECTION", "here") // this process knows better than those above it
	if sshConnection() != "here" {
		t.Errorf("connection = %q", sshConnection())
	}
}

func TestParseSSHConnection(t *testing.T) {
	want := sshSession{netip.MustParseAddrPort("192.0.2.7:51000"), netip.MustParseAddrPort("198.51.100.1:22")}
	for v, ok := range map[string]bool{
		"192.0.2.7 51000 198.51.100.1 22":               true,
		"::ffff:192.0.2.7 51000 ::ffff:198.51.100.1 22": true,
		"": false, "192.0.2.7 51000 198.51.100.1": false, "UNKNOWN 65535 UNKNOWN 65535": false, "192.0.2.7 99999 198.51.100.1 22": false,
	} {
		if got, gotOK := parseSSHConnection(v); gotOK != ok || ok && got != want {
			t.Errorf("%q = %v, %v", v, got, gotOK)
		}
	}
	if got, ok := parseSSHConnection("fe80::1%lo 1 fe80::2%lo 22"); !ok || got.client.Port() != 1 {
		t.Errorf("a link-local address = %v, %v", got, ok)
	}
}

func TestSSHReplies(t *testing.T) {
	session := sshSession{netip.MustParseAddrPort("127.0.0.1:9"), netip.MustParseAddrPort("127.0.0.1:22")}
	now, ok := wayBack(session)
	if !ok {
		t.Fatal("no way to this system")
	}
	const other = "another way"
	gone := tcpProgress{acked: ^uint64(0)}
	for name, c := range map[string]struct {
		at   []tcpProgress // one reading after another; the last stays
		way  string
		want bool
	}{
		"acknowledged":                      {[]tcpProgress{{acked: 100}, {100, 50}, {150, 0}}, other, true},
		"never acknowledged":                {[]tcpProgress{{acked: 100}, {100, 50}}, now, false},
		"only what was sent before arrived": {[]tcpProgress{{100, 50}, {150, 0}, {150, 80}}, now, false},
		"nothing sent, the route is as was": {[]tcpProgress{{acked: 100}}, now, true},
		"nothing sent, the route has moved": {[]tcpProgress{{acked: 100}}, other, false},
		"unknown, the route is as it was":   {nil, now, true},
		"unknown, the route has moved":      {nil, other, false},
		"the session is gone":               {[]tcpProgress{{acked: 100}, gone}, now, false},
		"the session is gone at once":       {[]tcpProgress{gone}, now, false},
		"missed once, then acknowledged":    {[]tcpProgress{gone, {acked: 100}, {150, 0}}, other, true},
		"missed once, never acknowledged":   {[]tcpProgress{gone, {acked: 100}, {100, 50}}, now, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := 0
			r := &sshReplies{ssh: session, way: c.way, visible: c.at != nil, progress: func(sshSession) (tcpProgress, bool) {
				if c.at == nil {
					return tcpProgress{}, false
				}
				p := c.at[min(i, len(c.at)-1)]
				i++
				if p == gone {
					return tcpProgress{}, false
				}
				return p, true
			}}
			r.tunnelUp()
			if got := r.reach(); got != c.want {
				t.Errorf("reach = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("not found until it is too late to tell what is new", func(t *testing.T) {
		t.Parallel()
		found := false
		r := &sshReplies{ssh: session, way: now, visible: true, progress: func(sshSession) (tcpProgress, bool) {
			return tcpProgress{acked: 100}, found
		}}
		r.tunnelUp()
		if found = true; r.reach() {
			t.Error("bytes from before the tunnel count")
		}
	})
}
