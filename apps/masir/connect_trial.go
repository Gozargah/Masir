package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Turning the tunnel on from a remote session, by connecting (cmdConnect) or by starting a
// daemon that brings a saved tunnel up (startDaemon). The tunnel can cut the session off, and
// then nothing this process does can be relied on, so the daemon only tries the tunnel: it
// turns it off again by itself unless it hears in time that the person still gets answers.

const (
	defaultConfirmSeconds = 20
	minConfirmSeconds     = 5
	maxConfirmSeconds     = 600
	// unattendedSeconds covers what masir checks itself when there is nobody to ask:
	// the session (settleWait and reachWait), then the connection.
	unattendedSeconds = 60
)

// connectTrial is a tunnel that has to prove itself.
type connectTrial struct {
	seconds int
	path    replies   // set when nobody can be asked
	id      string    // empty until the tunnel is up
	ends    time.Time // when the daemon ends it; zero while unknown
	command string    // what the person ran
	without []string  // commands that do the same without a tunnel, if there are any
	// daemon is the daemon that runs the trial, if it still runs.
	daemon func() (pb.DaemonServiceClient, bool)
}

var errNoDaemon = errors.New("no masir daemon runs")

// newTrialID names a trial that the daemon begins by itself.
func newTrialID() string { return rand.Text() }

// newConnectTrial decides whether command turns the tunnel on on trial; nil when it doesn't.
// It refuses, before anything changed, when nobody can be asked and masir couldn't tell by
// itself.
func newConnectTrial(a args, command string, without ...string) (*connectTrial, error) {
	seconds, err := confirmSeconds(a)
	if err != nil {
		return nil, err
	}
	if a.boolean("yes", false) || !remoteSession() {
		return nil, nil
	}
	t := &connectTrial{seconds: seconds, command: command, without: without, daemon: runningDaemon}
	if interactiveFn() && !ui.Unsized() {
		return t, nil
	}
	path, ok := watchReplies()
	if !ok {
		return nil, &userError{
			headline: "The tunnel could cut this remote session off, and there is no terminal to ask on.",
			advice:   t.anyway(),
			note:     "Nothing was changed.",
		}
	}
	t.seconds, t.path = unattendedSeconds, path
	return t, nil
}

// confirmSeconds is how long a person has to confirm the tunnel.
func confirmSeconds(a args) (int, error) {
	v := a.str("confirm-within")
	if v == "" {
		return defaultConfirmSeconds, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < minConfirmSeconds || n > maxConfirmSeconds {
		return 0, fail("--confirm-within takes a number of seconds from %d to %d", minConfirmSeconds, maxConfirmSeconds)
	}
	return n, nil
}

// anyway is how to do the same without a trial.
func (t *connectTrial) anyway() advice {
	if len(t.without) == 0 {
		return advice{"Do it anyway:", []string{t.command + " --yes"}}
	}
	return advice{"Do it anyway, or without the tunnel:", append([]string{t.command + " --yes"}, t.without...)}
}

func (t *connectTrial) attended() bool { return t.path == nil }

// announce says what is about to happen while the person can still read it.
func (t *connectTrial) announce() {
	if t.attended() {
		ui.Info(fmt.Sprintf("This is a remote session, and the tunnel can cut it off. Once the tunnel is up, masir asks you to type a code. "+
			"Without it, the tunnel turns off again by itself after %d seconds. If this session freezes, wait that long, then log in again.", t.seconds))
		return
	}
	ui.Info("This is a remote session with no terminal to ask on. masir keeps the tunnel only if the session still gets its answers and the connection works; otherwise it turns the tunnel off again.")
}

// surviveHangup keeps masir going long enough to say no when the session is lost. A closing
// terminal hangs up twice, once from the system and once from the shell: the first one cancels
// appCtx, and the second would end masir. Without a terminal, printing to sshd's closed pipe
// would.
func surviveHangup() { signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGPIPE) }

// start brings the tunnel up on trial. When it was on already, there is no trial and id
// stays empty.
func (t *connectTrial) start() error {
	surviveHangup()
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.StartTunTrialResponse, error) {
		return c.StartTunTrial(ctx, &pb.StartTunTrialRequest{Seconds: uint32(t.seconds)})
	})
	if err != nil {
		return err
	}
	t.id = res.TrialId
	if t.id != "" && !t.attended() {
		t.path.tunnelUp()
	}
	return nil
}

// settle keeps the tunnel once it has proved itself, or turns it off and says why.
func (t *connectTrial) settle(check func() *connectivity) error {
	prove := t.ask
	if !t.attended() {
		prove = func() error { return t.verify(check) }
	}
	err := prove()
	if quit := appCtx.Err(); quit != nil {
		err = quit // what failed because of that says nothing
	}
	if err != nil {
		if cancelled(err) {
			_ = t.end(false)
			ui.Info(t.left())
		}
		return err
	}
	if err := t.end(true); err != nil {
		if errorReason(err) == "TRIAL_OVER" {
			return t.late()
		}
		cliDiagnostic("Keep the tunnel", err)
		return t.back("masir couldn't keep the tunnel, so it is off again.",
			advice{"The log says why:", []string{"masir logs"}})
	}
	ui.Success("Confirmed. The tunnel stays on.")
	return nil
}

// verify stands in for a person who can't be asked. check tests the connection; nil skips
// that.
func (t *connectTrial) verify(check func() *connectivity) error {
	if !t.path.reach() {
		return t.back("The tunnel cut this session off, so masir turned it off again.",
			t.anyway())
	}
	if check == nil {
		return nil
	}
	if conn := check(); conn.failed() {
		return t.back("The connection doesn't work, so masir turned the tunnel off again.", conn.advice())
	}
	return nil
}

// ask has the person type a code. Only somebody who still sees the screen can: when just
// the way back is cut, keys pressed at a frozen screen arrive all the same, and any of them
// would have answered a yes-or-no question.
func (t *connectTrial) ask() error {
	ends := t.ends
	if ends.IsZero() {
		ends = time.Now().Add(time.Duration(t.seconds) * time.Second)
	}
	ctx, cancel := context.WithDeadline(appCtx, ends)
	defer cancel()
	code := trialCode()
	_, err := askCode(ctx, fmt.Sprintf("Type %s to keep the tunnel", code), func(v string) error {
		if v != code {
			return fail("type %s, or press Esc to turn the tunnel off", code)
		}
		return nil
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return t.late()
	case cancelled(err):
		return err
	default: // the terminal is gone
		return t.back("Nobody could confirm the tunnel, so masir turned it off again.", advice{})
	}
}

// Replaceable, so tests can answer without a terminal.
var askCode, trialCode = ui.TextUntil, newTrialCode

func newTrialCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(900))
	if err != nil {
		panic(err) // crypto/rand doesn't fail
	}
	return strconv.FormatInt(100+n.Int64(), 10)
}

func (t *connectTrial) late() error {
	if !t.ends.IsZero() && time.Until(t.ends) > time.Second {
		return t.back("The trial ended before the tunnel was confirmed: the daemon restarted, or masir was turned on or off somewhere else.", advice{})
	}
	return t.back(fmt.Sprintf("Nobody confirmed the tunnel within %d seconds, so it was turned off again.", t.seconds),
		advice{"To have more time, or not to be asked:", []string{t.command + " --confirm-within 60", t.command + " --yes"}})
}

// back makes sure the tunnel is off and returns the failure that says so.
func (t *connectTrial) back(headline string, adv advice) error {
	_ = t.end(false)
	return coded(exitRolledBack, &userError{headline: headline, details: t.left(), advice: adv})
}

// end tells the daemon how the trial ended. It works while masir is being stopped too: a
// closed terminal is one of the ways to say no. It never starts a daemon: a trial ends with
// the one that ran it.
func (t *connectTrial) end(keep bool) error {
	c, ok := t.daemon()
	if !ok {
		return errNoDaemon
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(appCtx), 30*time.Second)
	defer cancel()
	_, err := c.EndTunTrial(ctx, &pb.EndTunTrialRequest{TrialId: t.id, Keep: keep})
	return err
}

// left says what runs after a trial that failed.
func (t *connectTrial) left() string {
	unknown := fmt.Sprintf("The daemon turns the tunnel off by itself within %d seconds.", t.seconds)
	st, err := statusFrom(t.daemon)
	switch {
	case errors.Is(err, errNoDaemon):
		return "The masir daemon isn't running, so the tunnel is off."
	case err != nil || st.TunTrialEndsAtMs != 0:
		return unknown
	case st.TunRunning: // somebody else turned it on meanwhile
		return "The tunnel is on: it was turned on somewhere else meanwhile."
	case st.ProxyRunning:
		return "The tunnel is off, and the proxy on " + st.ProxyAddress + " still runs. The tunnel stays off until you turn it on with `masir connect`."
	default:
		return "The tunnel is off, and so is masir."
	}
}
