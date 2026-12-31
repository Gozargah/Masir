package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	osuser "os/user"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/startrequest"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Starting a daemon brings a saved tunnel up at once. From a remote session that is the same
// risk as connecting, so it is the same trial (see connectTrial). The daemon begins it by
// itself, because the tunnel comes up before anybody can ask for one: it learns from a start
// request that a command waits, however the service manager started it.

// daemonStarter is a command that is about to start a daemon.
type daemonStarter struct {
	command string // what the person runs
	user    string // who the daemon serves; empty: see servedUser
	// privileged is whether that daemon can have a tunnel at all, and installs whether it
	// will be this masir rather than the installed service's.
	privileged, installs bool
}

// Replaceable, so tests need no service, files or terminal.
var (
	savedTunnel       = savedTunnelOf
	holdStartRequest  = holdStartRequestFor
	triesTunnel       = binaryTriesTunnel
	confirmUnsafely   = ui.Confirm
	servedDaemonAt    = daemonAt
	abandonedStartFor = 1500 * time.Millisecond
)

// run calls start, which starts the daemon. When that would bring the tunnel up in a remote
// session that doesn't have it yet, the tunnel has to prove itself afterwards.
func (d daemonStarter) run(a args, start func() error) error {
	if _, err := confirmSeconds(a); err != nil {
		return err
	}
	// The masir that asked for permission watches for the one that got it.
	if a.boolean("watched", false) || elevatedResult != "" {
		return start()
	}
	if a.boolean("yes", false) || !d.privileged || !remoteSession() {
		return start()
	}
	switch tunnel, err := savedTunnel(d.user); {
	case err != nil:
		cliDiagnostic("Read the saved state", err)
		return d.unsafely("masir can't read whether the daemon will turn the tunnel on.", advice{}, start)
	case !tunnel:
		return start()
	}
	daemon := d.daemon()
	before, _ := statusFrom(daemon)
	if before.GetTunRunning() && before.GetTunTrialEndsAtMs() == 0 {
		// The session lives with this tunnel, or is lost already. What comes back is the same
		// one, so there is nothing to find out, and nothing to win by risking it.
		return start()
	}
	if !d.installs && serviceIsInstalled() && !triesTunnel(serviceBinaryPath()) {
		return d.unsafely("The installed masir service is older than this masir, and turns the tunnel on for good as soon as it starts.",
			advice{"Update the service first:", []string{"masir update"}}, start)
	}
	t, err := newConnectTrial(a, d.command)
	if err != nil || t == nil {
		return err
	}
	t.daemon, t.id = daemon, newTrialID()
	request, err := holdStartRequest(d.user, startrequest.Request{ID: t.id, Seconds: t.seconds})
	if errors.Is(err, startrequest.ErrHeld) {
		return fail("another masir command is starting the daemon right now")
	}
	if err != nil {
		cliDiagnostic("Ask for a trial", err)
		return d.unsafely("masir can't ask the daemon to try the tunnel first.", advice{}, start)
	}
	defer request.Release()
	t.announce()
	surviveHangup()
	if err := start(); err != nil {
		t.abandon(before.GetStartedAtMs())
		return err
	}
	return t.watch(a)
}

// watch settles a trial that the daemon has begun.
func (t *connectTrial) watch(a args) error {
	st, err := statusFrom(t.daemon)
	switch {
	case err != nil:
		return t.back("masir couldn't tell what runs, so it turned the tunnel off again.", advice{})
	case st.TunTrialEndsAtMs == 0 && st.TunRunning:
		ui.Warn("The daemon turned the tunnel on without a trial. If it cuts this session off, nothing turns it off again.")
		return nil
	case st.TunTrialEndsAtMs == 0:
		return advised("The daemon runs, but the tunnel stayed off.", "Its log says why:", "masir logs")
	case !st.TunRunning:
		return t.back("The tunnel didn't come up: "+st.LastError, advice{"The log says more:", []string{"masir logs"}})
	}
	t.ends = time.UnixMilli(st.TunTrialEndsAtMs)
	if !t.attended() {
		t.path.tunnelUp()
	}
	ui.Success("The tunnel is on.")
	var check func() *connectivity
	if a.boolean("check", true) {
		check = func() *connectivity {
			c, ok := t.daemon() // not connectionOf's: behind sudo that would be root's own
			if !ok {
				return nil
			}
			return connectionThrough(c, st)
		}
	}
	return t.settle(check)
}

// abandon is for a start that failed or that the person broke off. The daemon may be on its
// way all the same, and must still find the request, or it would take this for a boot and
// keep the tunnel. started is when the daemon from before began, 0 without one.
func (t *connectTrial) abandon(started int64) {
	for begin := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		st, err := statusFrom(t.daemon) // waits for a daemon that is booting
		if err == nil && st.TunTrialEndsAtMs != 0 {
			_ = t.end(false)
			ui.Info(t.left())
			return
		}
		if err == nil && st.StartedAtMs != started {
			return
		}
		patience := abandonedStartFor
		// The old daemon is gone, so the new one is coming; or it is there and still boots.
		if err != nil && (started != 0 || !errors.Is(err, errNoDaemon)) {
			patience *= 10
		}
		if time.Since(begin) > patience {
			return
		}
	}
}

// unsafely starts the daemon without a trial if the person wants that, and refuses when
// nobody can be asked.
func (d daemonStarter) unsafely(why string, adv advice, start func() error) error {
	refused := &userError{headline: why, details: "If the tunnel cuts this remote session off, nothing turns it off again.", advice: adv, note: "Nothing was changed."}
	refused.advice.cmds = append(refused.advice.cmds, d.command+" --yes")
	if len(adv.cmds) == 0 {
		refused.advice.text = "Do it anyway:"
	} else {
		refused.advice.text = strings.TrimSuffix(adv.text, ":") + ", or do it anyway:"
	}
	if !interactiveFn() || ui.Unsized() {
		return refused
	}
	ui.Warn(why + " " + refused.details)
	ok, err := confirmUnsafely("Do it anyway?", false)
	if err != nil {
		return err
	}
	if !ok {
		return refused
	}
	return start()
}

// servedUID is servedUser as a number; -1 on Windows, where it is no number.
func servedUID(user string) int {
	if uid, err := strconv.Atoi(servedUser(user)); err == nil {
		return uid
	}
	return -1
}

func (d daemonStarter) ownDaemon() bool { return servesCaller(d.user) }

// servesCaller reports whether the daemon that serves user is this process's own. Behind
// sudo or doas it never is: root there has the environment of somebody else.
func servesCaller(user string) bool {
	uid := servedUID(user)
	return uid < 0 || uid == os.Getuid() && !behindUser()
}

// daemon finds the daemon that serves d.user: this person's own, or for root somebody's.
func (d daemonStarter) daemon() func() (pb.DaemonServiceClient, bool) {
	if d.ownDaemon() {
		return runningDaemon
	}
	sock := serviceSocket(d.user)
	return func() (pb.DaemonServiceClient, bool) { return servedDaemonAt(sock) }
}

// daemonAt is the daemon that answers on sock.
func daemonAt(sock string) (pb.DaemonServiceClient, bool) {
	if !client.AliveAt(sock) {
		return nil, false
	}
	_, c, err := client.DialSocket(sock) // the process ends soon after; nothing to close
	return c, err == nil
}

// servedDir is where the daemon that serves user keeps its files.
func servedDir(user string) (string, error) {
	if servesCaller(user) {
		return paths.ConfigDirNoCreate()
	}
	u, err := osuser.LookupId(strconv.Itoa(servedUID(user)))
	if err != nil {
		return "", err
	}
	return paths.ConfigDirOf(u.HomeDir), nil
}

func savedTunnelOf(user string) (bool, error) {
	dir, err := servedDir(user)
	if err != nil {
		return false, err
	}
	return masird.StartsTunnel(dir)
}

func holdStartRequestFor(user string, r startrequest.Request) (interface{ Release() }, error) {
	dir, err := servedDir(user)
	if err != nil {
		return nil, err
	}
	return startrequest.Hold(dir, servedUID(user), r)
}

// binaryTriesTunnel asks a masir that isn't this one whether its daemon knows start requests.
func binaryTriesTunnel(bin string) bool {
	ctx, cancel := context.WithTimeout(appCtx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "daemon", "tries-tunnel").Output()
	return err == nil && strings.TrimSpace(string(out)) == "yes"
}

// daemonTriesTunnel is the answer. A masir from before it doesn't know the command.
func daemonTriesTunnel(args) error {
	_, err := os.Stdout.WriteString("yes\n")
	return err
}

// statusFrom works while masir is being stopped too, and never starts a daemon.
func statusFrom(daemon func() (pb.DaemonServiceClient, bool)) (*pb.Status, error) {
	c, ok := daemon()
	if !ok {
		return nil, errNoDaemon
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(appCtx), statusTimeout)
	defer cancel()
	res, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
	return res.GetStatus(), err
}
