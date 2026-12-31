//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	osuser "os/user"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/startrequest"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// starting is a system whose service is about to be started.
type starting struct {
	session
	up       bool // the tunnel is up already
	noTunnel bool // the saved state has none
	unread   bool // and can't be read
	old      bool // the service doesn't know start requests
	busy     bool // another command starts the daemon
	fails    bool // the tunnel doesn't come up
	noNet    bool
	short    bool  // the trial is over in a moment
	breaks   error // starting fails, after the daemon is on its way
	confirm  bool  // the answer to starting without a trial
}

type heldRequest struct{ release func() }

func (h heldRequest) Release() { h.release() }

func setupStart(t *testing.T, s starting) *connectDaemon {
	t.Helper()
	f := setupConnect(t, s.session)
	f.noNet = s.noNet
	f.set(s.up, true)
	f.st.StartedAtMs = 1
	oldInstalled, oldAlive, oldSilent, oldRestart, oldWait := serviceIsInstalled, serviceAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn
	oldSaved, oldHold, oldTries, oldConfirm, oldElevate, oldElevated := savedTunnel, holdStartRequest, triesTunnel, confirmUnsafely, elevate, elevated
	oldGeo, oldSupported, oldSocket, oldFor := preflightGeoForInstall, serviceIsSupported, liveDaemonSocket, abandonedStartFor
	t.Cleanup(func() {
		serviceIsInstalled, serviceAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn = oldInstalled, oldAlive, oldSilent, oldRestart, oldWait
		savedTunnel, holdStartRequest, triesTunnel, confirmUnsafely, elevate, elevated = oldSaved, oldHold, oldTries, oldConfirm, oldElevate, oldElevated
		preflightGeoForInstall, serviceIsSupported, liveDaemonSocket, abandonedStartFor = oldGeo, oldSupported, oldSocket, oldFor
	})
	abandonedStartFor = 0
	alive := daemonAliveFn
	stubMachine(t, currentUser(), "")
	daemonAliveFn = alive
	held := false
	begin := func() error {
		f.calls = append(f.calls, "start")
		f.st.StartedAtMs = 2
		f.set(true, !s.noTunnel && !s.fails)
		if held && !s.old {
			lasts := time.Duration(f.seconds) * time.Second
			if s.short {
				lasts = 50 * time.Millisecond
			}
			f.st.TunTrialEndsAtMs = time.Now().Add(lasts).UnixMilli()
		}
		return s.breaks
	}
	serviceIsInstalled = func() bool { return true }
	serviceAliveFn = func() bool { return false }
	canElevateSilentlyFn = func() bool { return true }
	elevated = func() bool { return false }
	restartServiceFn = begin
	waitServiceReadyFn = func(string) error { return nil }
	preflightGeoForInstall = func(string) error { return nil }
	serviceIsSupported = func() bool { return true }
	liveDaemonSocket = func() (string, bool) { return "", false }
	elevate = func(argv ...string) error {
		if !slices.Contains(argv, "--watched") {
			t.Errorf("the masir with root rights would ask too: %v", argv)
		}
		return begin()
	}
	savedTunnel = func(string) (bool, error) {
		if s.unread {
			return false, errors.New("permission denied")
		}
		return !s.noTunnel, nil
	}
	triesTunnel = func(string) bool { return !s.old }
	confirmUnsafely = func(string, bool) (bool, error) { f.calls = append(f.calls, "unsafe?"); return s.confirm, nil }
	holdStartRequest = func(_ string, r startrequest.Request) (interface{ Release() }, error) {
		if s.busy {
			return nil, startrequest.ErrHeld
		}
		held, f.id, f.seconds = true, r.ID, uint32(r.Seconds)
		return heldRequest{func() { held = false }}, nil
	}
	t.Cleanup(func() {
		if held {
			t.Error("the request outlives the command")
		}
	})
	return f
}

func TestStartingASavedTunnel(t *testing.T) {
	works, cut := fakeReplies{ok: true}, fakeReplies{ok: false}
	attended := session{remote: true, terminal: true, answer: typeCode}
	for name, c := range map[string]struct {
		at    starting
		argv  []string
		calls string
		exit  int
		tun   bool
		says  []string
		quiet []string
	}{
		"local":           {calls: "start", tun: true, quiet: []string{"remote session"}},
		"no saved tunnel": {at: starting{session: attended, noTunnel: true}, calls: "start", quiet: []string{"remote session"}},
		"the tunnel is up already": {
			at: starting{session: attended, up: true}, calls: "start", tun: true, quiet: []string{"remote session"}},
		"--yes": {at: starting{session: attended}, argv: []string{"--yes"}, calls: "start", tun: true, quiet: []string{"remote session"}},

		"confirmed": {
			at: starting{session: attended}, calls: "start ask keep", tun: true, says: []string{"after 20 seconds", "The tunnel is on.", "Confirmed"}},
		"declined": {
			at:    starting{session: session{remote: true, terminal: true, answer: func(context.Context, func(string) error) (string, error) { return "", ui.ErrCancel }}},
			calls: "start ask back", exit: 130},
		"nobody answers": {
			at:   starting{session: session{remote: true, terminal: true, answer: noAnswer}, short: true},
			argv: []string{"--confirm-within", "5"}, calls: "start ask back", exit: exitRolledBack,
			says: []string{"within 5 seconds", "CMD --confirm-within 60"}},
		"the tunnel doesn't come up": {
			at: starting{session: attended, fails: true}, calls: "start back", exit: exitRolledBack, says: []string{"didn't come up"}},
		"starting breaks off": {
			at: starting{session: attended, breaks: errors.New("boom")}, calls: "start back", exit: 1},

		"unattended, works":   {at: starting{session: session{remote: true, path: works}}, calls: "start tunnel up reach keep", tun: true, says: []string{"Confirmed"}},
		"unattended, cut off": {at: starting{session: session{remote: true, path: cut}}, calls: "start tunnel up reach back", exit: exitRolledBack, says: []string{"cut this session off", "CMD --yes"}},
		"unattended, offline": {at: starting{session: session{remote: true, path: works}, noNet: true}, calls: "start tunnel up reach back", exit: exitRolledBack},
		"unattended, no way to tell": {
			at: starting{session: session{remote: true}}, exit: 1, says: []string{"CMD --yes", "Nothing was changed."}},

		"an older service": {
			at: starting{session: attended, old: true, confirm: true}, calls: "unsafe? start", tun: true, says: []string{"is older than this masir"}},
		"an older service, declined": {
			at: starting{session: attended, old: true}, calls: "unsafe?", exit: 1, says: []string{"Nothing was changed.", "masir update", "CMD --yes"}},
		"an older service, unattended": {
			at: starting{session: session{remote: true, path: works}, old: true}, exit: 1, says: []string{"nothing turns it off again", "Nothing was changed."}},
		"the saved state can't be read, unattended": {
			at: starting{session: session{remote: true, path: works}, unread: true}, exit: 1, says: []string{"CMD --yes"}},
		"another command starts it": {at: starting{session: attended, busy: true}, exit: 1, says: []string{"Another masir command"}},
		"a wrong number of seconds": {argv: []string{"--confirm-within", "x"}, exit: 1, says: []string{"from 5 to 600"}},
	} {
		for _, command := range []string{"start", "restart", "enable"} {
			t.Run(name+"/"+command, func(t *testing.T) {
				if c.at.old && command == "enable" {
					t.Skip("it installs this masir")
				}
				f := setupStart(t, c.at)
				out, code := runCLI(t, append([]string{"daemon", command}, c.argv...)...)
				if code != c.exit {
					t.Errorf("exit %d, want %d", code, c.exit)
				}
				if got := strings.Join(f.calls, " "); got != c.calls {
					t.Errorf("calls %q, want %q", got, c.calls)
				}
				if c.calls != "" && !c.at.noTunnel && strings.Contains(c.calls, "start") && f.st.TunRunning != c.tun {
					t.Errorf("tunnel %v, want %v", f.st.TunRunning, c.tun)
				}
				flat := strings.Join(strings.Fields(out), " ")
				for _, want := range c.says {
					if want = strings.ReplaceAll(want, "CMD", "masir daemon "+command); !strings.Contains(flat, want) {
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
}

// The masir with root rights is watched by the one that asked for them.
func TestTheElevatedMasirStartsNoTrialOfItsOwn(t *testing.T) {
	setupStart(t, starting{session: session{remote: true, terminal: true}})
	ran := false
	d := daemonStarter{command: "x", privileged: true}
	if err := d.run(args{flags: map[string][]string{"watched": {"true"}}}, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v, %v", ran, err)
	}
	ran = false
	elevatedResult = "somewhere"
	defer func() { elevatedResult = "" }()
	if err := d.run(args{}, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("on Windows: ran=%v, %v", ran, err)
	}
}

// `ssh host sudo masir daemon restart`: root has no daemon of its own here, and the one it
// started serves somebody else. That one has to answer for the connection.
func TestARestartBehindSudoTestsTheConnection(t *testing.T) {
	for name, c := range map[string]struct {
		noNet, tun bool
		calls      string
		exit       int
		says       string
	}{
		"works":   {tun: true, calls: "start tunnel up reach keep", says: "Confirmed"},
		"offline": {noNet: true, calls: "start tunnel up reach back", exit: exitRolledBack, says: "The connection doesn't work"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupStart(t, starting{session: session{remote: true, path: fakeReplies{ok: true}}, noNet: c.noNet})
			stubMachine(t, "4242", "")
			stubRoot(t, true, "4242")
			oldEnsure, oldServed := daemonEnsure, servedDaemonAt
			t.Cleanup(func() { daemonEnsure, servedDaemonAt = oldEnsure, oldServed })
			cachedClient = nil
			daemonEnsure = func(bool) error {
				t.Error("asked for a daemon of root's own")
				return errNoDaemon
			}
			servedDaemonAt = func(sock string) (pb.DaemonServiceClient, bool) {
				if want := paths.PrivilegedSocketPath(4242); sock != want {
					t.Errorf("asked the daemon on %s, want %s", sock, want)
				}
				return f, true
			}
			out, code := runCLI(t, "daemon", "restart")
			flat := strings.Join(strings.Fields(out), " ")
			if got := strings.Join(f.calls, " "); code != c.exit || got != c.calls || f.st.TunRunning != c.tun || !strings.Contains(flat, c.says) {
				t.Errorf("exit %d, calls %q, tunnel %v: %s", code, got, f.st.TunRunning, out)
			}
		})
	}
}

// Without a service the daemon runs as the person, and can have no tunnel.
func TestAnUnprivilegedDaemonNeedsNoTrial(t *testing.T) {
	setupStart(t, starting{session: session{remote: true}})
	ran := false
	if err := (daemonStarter{command: "x"}).run(args{}, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v, %v", ran, err)
	}
}

// What the start would be refused for is said before anybody reads about a tunnel on trial.
func TestARefusedStartAnnouncesNoTrial(t *testing.T) {
	for name, c := range map[string]struct {
		argv []string
		at   func(t *testing.T)
		says string
	}{
		"enable for root beside another account's service": {[]string{"enable", "--user", "0"}, func(t *testing.T) { stubMachine(t, "4242", "") }, "serves user4242, not root"},
		"enable without a service manager":                 {[]string{"enable"}, func(*testing.T) { serviceIsSupported = func() bool { return false } }, ""},
		"restart beside root's daemon": {[]string{"restart"}, func(t *testing.T) {
			stubMachine(t, "", "0")
			stubRoot(t, true, "4242")
		}, "already serves root"},
		"restart of what the container runs": {[]string{"restart"}, func(t *testing.T) {
			stubMachine(t, "", "")
			stubRoot(t, true, "")
			first := firstProcessFn
			t.Cleanup(func() { firstProcessFn = first })
			firstProcessFn, daemonAliveFn = func() bool { return true }, func() bool { return true }
		}, "docker restart"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupStart(t, starting{session: session{remote: true, terminal: true, answer: typeCode}})
			c.at(t)
			out, code := runCLI(t, append([]string{"daemon"}, c.argv...)...)
			if flat := strings.Join(strings.Fields(out), " "); code != 1 || len(f.calls) != 0 || strings.Contains(flat, "remote session") || !strings.Contains(flat, c.says) {
				t.Errorf("exit %d, calls %v: %s", code, f.calls, out)
			}
		})
	}
}

// The daemon looks for the request in the directory of whom it serves, so that is where the
// command has to put it, whatever kind of definition says who that is.
func TestWhereAStartRequestGoes(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	own, err := paths.ConfigDirNoCreate()
	if err != nil {
		t.Fatal(err)
	}
	root, err := osuser.LookupId("0")
	if err != nil {
		t.Fatal(err)
	}
	roots := paths.ConfigDirOf(root.HomeDir)
	for name, c := range map[string]struct {
		definition string // of the service; empty: there is none
		root       bool
		sudo, user string
		uid, dir   string
	}{
		"systemd":                            {definition: "ExecStart=/x/masir daemon run --user " + me, uid: me, dir: own},
		"OpenRC":                             {definition: `command_args="daemon run --user ` + me + `"`, uid: me, dir: own},
		"rc.d":                               {definition: "command_args=\"-f -r /bin/sh -c 'exec /x/masir daemon run --user " + me + " >>/var/log/masird.log'\"", uid: me, dir: own},
		"rc.d, for root":                     {definition: "exec /x/masir daemon run --user 0 >>/var/log/masird.log", root: true, uid: "0", dir: roots},
		"launchd":                            {definition: "<string>--user</string>\n\t<string>" + me + "</string>", uid: me, dir: own},
		"OpenRC, for root":                   {definition: `command_args="daemon run --user 0"`, root: true, uid: "0", dir: roots},
		"OpenRC, for root, by someone":       {definition: `command_args="daemon run --user 0"`, uid: "0", dir: roots},
		"someone's service, through sudo":    {definition: `command_args="daemon run --user ` + me + `"`, root: true, sudo: "0", uid: me},
		"no service":                         {uid: me, dir: own},
		"no service, for root":               {root: true, uid: "0", dir: roots},
		"no service, through sudo":           {root: true, sudo: me, uid: me},
		"installing for root":                {root: true, user: "0", uid: "0", dir: roots},
		"installing for root beside another": {definition: "--user " + me, user: "0", uid: "0", dir: roots},
	} {
		t.Run(name, func(t *testing.T) {
			stubMachine(t, "", "")
			stubRoot(t, c.root, c.sudo)
			if c.definition != "" {
				if err := os.WriteFile(serviceDefinitionPathFn(), []byte(c.definition+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := strconv.Itoa(servedUID(c.user)); got != c.uid {
				t.Errorf("uid %s, want %s", got, c.uid)
			}
			dir, err := servedDir(c.user)
			if err != nil {
				t.Fatal(err)
			}
			if c.dir != "" && dir != c.dir {
				t.Errorf("dir %s, want %s", dir, c.dir)
			}
		})
	}
}

func TestADaemonThatBringsTheTunnelUpAnywayIsReported(t *testing.T) {
	f := setupStart(t, starting{session: session{remote: true, terminal: true}})
	f.set(true, true)
	f.st.TunTrialEndsAtMs = 0
	tr := &connectTrial{seconds: 20, daemon: func() (pb.DaemonServiceClient, bool) { return f, true }}
	out := printed(t, func() {
		if err := tr.watch(args{}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(strings.Join(strings.Fields(out), " "), "without a trial") {
		t.Fatalf("it pretends: %s", out)
	}
}

// bootingDaemon accepts calls and doesn't answer them before it is up.
type bootingDaemon struct {
	*connectDaemon
	up time.Time
}

func (d bootingDaemon) GetStatus(ctx context.Context, r *pb.GetStatusRequest, o ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case <-time.After(time.Until(d.up)):
		return d.connectDaemon.GetStatus(ctx, r, o...)
	}
}

// Nothing ran before, and the start failed because the daemon took too long to answer. It
// still comes, and finds the request only while masir waits.
func TestAFailedStartWaitsForADaemonThatBoots(t *testing.T) {
	f := setupStart(t, starting{session: session{remote: true, terminal: true}})
	oldTimeout := statusTimeout
	t.Cleanup(func() { statusTimeout = oldTimeout })
	statusTimeout, abandonedStartFor = 50*time.Millisecond, 100*time.Millisecond
	f.id = "t1"
	f.st.StartedAtMs, f.st.TunTrialEndsAtMs = 2, time.Now().Add(time.Minute).UnixMilli()
	f.set(true, true)
	d := bootingDaemon{f, time.Now().Add(400 * time.Millisecond)}
	tr := &connectTrial{seconds: 20, id: "t1", daemon: func() (pb.DaemonServiceClient, bool) { return d, true }}
	tr.abandon(0)
	if strings.Join(f.calls, " ") != "back" || f.st.TunRunning {
		t.Fatalf("calls %v, tunnel %v", f.calls, f.st.TunRunning)
	}
}

// The old daemon can take seconds to stop after Ctrl-C has ended the wait for it.
func TestABrokenOffRestartStillWatchesTheDaemonThatComes(t *testing.T) {
	f := setupStart(t, starting{session: session{remote: true, terminal: true}})
	abandonedStartFor = 100 * time.Millisecond
	f.id = "t1"
	comes := time.Now().Add(400 * time.Millisecond)
	tr := &connectTrial{seconds: 20, id: "t1", daemon: func() (pb.DaemonServiceClient, bool) {
		if time.Now().Before(comes) {
			return nil, false
		}
		if f.st.StartedAtMs == 1 {
			f.st.StartedAtMs, f.st.TunTrialEndsAtMs = 2, time.Now().Add(time.Minute).UnixMilli()
			f.set(true, true)
		}
		return f, true
	}}
	tr.abandon(1)
	if strings.Join(f.calls, " ") != "back" || f.st.TunRunning {
		t.Fatalf("calls %v, tunnel %v", f.calls, f.st.TunRunning)
	}
	// Nothing was running and nothing comes: the person is not kept waiting.
	begin := time.Now()
	comes = begin.Add(time.Hour)
	if tr.abandon(0); time.Since(begin) > 600*time.Millisecond {
		t.Fatalf("waited %s for nothing", time.Since(begin))
	}
}
