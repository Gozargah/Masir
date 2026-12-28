// Package hold keeps traffic from going around the tunnel while the daemon restarts, as
// an update makes it do.
//
// The daemon's TUN and its routes end with its process, and until the next one has
// started every connection would leave directly. So a second process, the hold, opens a
// TUN of its own that nobody reads, with routes that win over both daemons' TUNs. Packets
// wait or are dropped there, and programs send them again a moment later.
//
// It must never cost somebody their network. The hold lets go once the new daemon's
// tunnel runs, or after Limit when it doesn't, and the system removes the TUN and its
// routes when the process ends for any other reason. That is why it is a process of its
// own: a new daemon that hangs can't keep it, and one that crashes doesn't have to clean up.
package hold

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Limit is how long traffic waits for the new daemon's tunnel. After it the network works
// without the tunnel, so somebody whose update failed can still get help.
const Limit = 30 * time.Second

const (
	pollEvery = 100 * time.Millisecond
	// askTimeout is for the running daemon, which may be busy applying a change.
	askTimeout = 3 * time.Second
	// startTimeout bounds what a hold that doesn't come up adds to a restart. The tunnel
	// still runs meanwhile.
	startTimeout = 5 * time.Second
	// claimWait is how long the end of a hold waits for the daemon that has the claim on
	// the system's DNS to restore it, or to end.
	claimWait = 5 * time.Second
	// cleanupLimit ends the process if its cleanup hangs. The system does the rest.
	cleanupLimit = 15 * time.Second
)

// What the hold tells the process that started it.
const (
	sayHolding = "holding"
	sayIdle    = "idle" // there is no tunnel, so nothing to hold
)

// Options are what Run needs to know.
type Options struct {
	Socket string // where the daemon answers, before the restart and after it
	// KeepDNS also blocks lookups to the local network's resolver on Windows, for every
	// program but this executable. It must be the daemon's own.
	KeepDNS bool
	// Ready gets one line, a reason if it fails, and is closed: a caller may wait for its end.
	Ready io.WriteCloser
}

// These are replaced in tests.
var (
	askStatus  = daemonStatus
	openBlock  = block
	takeLock   = lock
	takeClaim  = tryClaim
	exit       = os.Exit
	recoverDNS = func() error {
		m, err := systemdns.New()
		if err != nil {
			return err
		}
		return m.Recover()
	}
)

// Run holds traffic until the daemon that replaces the running one has its tunnel up, ctx
// ends, or Limit has passed. It needs the daemon's privileges.
func Run(ctx context.Context, o Options) error {
	say := func(line string) {
		_, _ = fmt.Fprintln(o.Ready, line)
		_ = o.Ready.Close()
	}
	before, err := askStatus(ctx, o.Socket, askTimeout)
	if err != nil || !before.GetTunRunning() {
		say(sayIdle)
		return nil
	}
	unlock, err := takeLock(ctx)
	if err != nil {
		say(err.Error())
		return err
	}
	b, err := openBlock(o.KeepDNS)
	if err != nil {
		unlock()
		say(err.Error()) // a Windows service has no stderr that could tell
		return fmt.Errorf("hold traffic: %w", err)
	}
	began := time.Now()
	say(sayHolding)

	ctx, cancel := context.WithTimeout(ctx, Limit)
	defer cancel()
	why := wait(ctx, o.Socket, before.GetStartedAtMs())
	// Traffic first: nothing below may keep somebody offline.
	defer time.AfterFunc(cleanupLimit, func() { exit(1) }).Stop()
	err = b.Close()
	unlock()
	log.Printf("traffic was held for %s while masir restarted: %s", time.Since(began).Round(time.Millisecond), why)
	return errors.Join(err, restoreDNS(o.Socket, before.GetStartedAtMs()))
}

// restoreDNS gives the system its own DNS back when no daemon does. The one that stopped
// left it pointing at itself, because traffic was held (see Active), and without a tunnel
// nothing answers there. A new daemon that serves restores it itself, or needs it.
func restoreDNS(socket string, before int64) error {
	for began := time.Now(); time.Since(began) < claimWait; time.Sleep(pollEvery) {
		st, err := askStatus(context.Background(), socket, time.Second)
		if err == nil && (st.GetTunRunning() || st.GetStartedAtMs() != before) {
			return nil
		}
		// With the claim no daemon can start meanwhile and take the DNS over.
		if release, ok := takeClaim(); ok {
			defer release()
			return recoverDNS()
		}
	}
	return recoverDNS() // the daemon that has the claim hangs
}

// wait returns when there is nothing to wait for anymore, and says why.
func wait(ctx context.Context, socket string, before int64) string {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "the tunnel didn't come back in time"
			}
			return "stopped"
		case <-t.C:
		}
		st, err := askStatus(ctx, socket, time.Second)
		switch {
		case err != nil || st.GetStartedAtMs() == before: // no daemon, or still the old one
		case st.GetTunRunning():
			return "the tunnel is back"
		case !st.GetSettings().GetPower() || !st.GetSettings().GetTun():
			return "the tunnel is off"
		}
	}
}

func daemonStatus(ctx context.Context, socket string, timeout time.Duration) (*pb.Status, error) {
	conn, c, err := client.DialSocket(socket)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
	if err != nil {
		return nil, err
	}
	return res.GetStatus(), nil
}

// Held is a hold that another process runs. The nil Held holds nothing.
type Held struct {
	cmd    *exec.Cmd
	exited chan struct{}
}

// Start runs `exe daemon hold` for the daemon that serves user and returns once traffic is
// held. It returns nil without an error when there is no tunnel. The hold outlives this
// process; its messages go to stderr, which may be nil.
func Start(exe, user string, stderr *os.File) (*Held, error) {
	args := []string{"daemon", "hold"}
	if user != "" {
		args = append(args, "--user", user)
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = detached()
	if stderr != nil {
		cmd.Stderr = stderr
	}
	return start(cmd, startTimeout)
}

func start(cmd *exec.Cmd, timeout time.Duration) (*Held, error) {
	// Not StdoutPipe: Wait would close it under the read below.
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd.Stdout = w
	err = cmd.Start()
	w.Close()
	if err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	said := make(chan string, 1)
	go func() {
		// Whatever else ends up on its stdout is only good as a reason.
		last := ""
		for lines := bufio.NewScanner(r); lines.Scan(); {
			if last = strings.TrimSpace(lines.Text()); last == sayHolding || last == sayIdle {
				break
			}
		}
		said <- last
	}()
	h := &Held{cmd: cmd, exited: exited}
	select {
	case line := <-said:
		switch line {
		case sayHolding:
			return h, nil
		case sayIdle:
			return nil, nil
		}
		h.Release()
		if line == "" {
			line = "the process that does it stopped"
		}
		return nil, errors.New(line)
	case <-time.After(timeout):
		h.Release()
		return nil, fmt.Errorf("traffic wasn't held within %s", timeout)
	}
}

// Release ends the hold early, for a restart that isn't going to happen.
func (h *Held) Release() {
	if h != nil {
		terminate(h.cmd.Process)
	}
}
