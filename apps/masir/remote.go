package main

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// sshVariables are what sshd sets for a session.
var sshVariables = []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"}

// remoteSession reports whether the person reaches this system over the network, where a
// tunnel that takes the wrong traffic cuts them off. A tmux or screen session answers for
// the login that started it, not for the one looking at it now.
var remoteSession = func() bool {
	for _, name := range sshVariables {
		if os.Getenv(name) != "" {
			return true
		}
	}
	if ssh, _ := sshAbove(); ssh {
		return true
	}
	return remoteDesktop()
}

// sshConnection is what sshd said about this session's connection, or "".
func sshConnection() string {
	if v := os.Getenv("SSH_CONNECTION"); v != "" {
		return v
	}
	_, v := sshAbove()
	return v
}

// sshAbove looks for an SSH session among the processes that led to this one, and for its
// connection. sudo drops sshd's variables, and `su -`, `sudo su -` and `sudo -i` start with a
// clean environment, which is how many people become root on a server. The session can be cut
// off all the same. The connection is only known where the system shows it, which takes root
// or the same account.
var sshAbove = func() (ssh bool, connection string) {
	for pid := os.Getppid(); pid > 1; {
		p, ok := processAt(pid)
		if !ok {
			break
		}
		if p.sshConnection != "" {
			return true, p.sshConnection
		}
		ssh = ssh || p.ssh
		if strings.HasPrefix(p.name, "sshd") || p.name == "dropbear" {
			return true, ""
		}
		pid = p.parent
	}
	return ssh, ""
}

// process is what sshAbove has to know about one.
type process struct {
	name          string // the kernel's, which can be cut short
	parent        int
	ssh           bool // sshd's variables are in its environment, when that can be read
	sshConnection string
}

// replies watches whether what this system sends still reaches the person.
type replies interface {
	tunnelUp()   // call it once the tunnel is up, before printing anything
	reach() bool // whether what was printed since then got there
}

// watchReplies is for the session masir runs in; false when there is no way to tell. Tests
// replace it.
var watchReplies = func() (replies, bool) {
	ssh, ok := parseSSHConnection(sshConnection())
	if !ok {
		return nil, false
	}
	source, ok := sourceToward(ssh.client)
	if !ok {
		return nil, false
	}
	_, visible := progressOf(ssh)
	return &sshReplies{ssh: ssh, source: source, visible: visible, progress: progressOf}, true
}

// sshSession is the TCP connection of an SSH session.
type sshSession struct{ client, server netip.AddrPort }

// parseSSHConnection reads sshd's SSH_CONNECTION: client address and port, then this
// system's.
func parseSSHConnection(v string) (sshSession, bool) {
	f := strings.Fields(v)
	if len(f) != 4 {
		return sshSession{}, false
	}
	end := func(addr, port string) (netip.AddrPort, bool) {
		ip, err := netip.ParseAddr(addr)
		n, perr := strconv.ParseUint(port, 10, 16)
		return netip.AddrPortFrom(ip.Unmap(), uint16(n)), err == nil && perr == nil
	}
	client, ok1 := end(f[0], f[1])
	server, ok2 := end(f[2], f[3])
	return sshSession{client, server}, ok1 && ok2
}

// sourceToward is the address this system would send from to reach dst, which tells the
// ways out apart. Connecting a UDP socket looks the route up and sends nothing.
func sourceToward(dst netip.AddrPort) (netip.Addr, bool) {
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		return netip.Addr{}, false
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), true
}

// How long sshReplies waits for the client to acknowledge what it was sent.
const (
	settleWait = 3 * time.Second
	reachWait  = 5 * time.Second
)

// tcpProgress is how far a TCP connection got: the bytes the other end acknowledged, and
// at most how many it hasn't yet.
type tcpProgress struct{ acked, inFlight uint64 }

// sshReplies judges an SSH session. The best evidence is the session itself: the client's
// acknowledgement of something sent after the tunnel came up has made the whole round
// trip, past every route and firewall. Where the system doesn't show that, or nothing was
// sent (the output goes to a file), the route has to do: replies mustn't have moved. A
// connection that is gone was cut off: the tunnel answers replies it knows nothing of with
// a reset, which ends the session on this side while the client still waits.
type sshReplies struct {
	ssh     sshSession
	source  netip.Addr // where replies left from before the tunnel
	visible bool       // the system showed the connection before the tunnel
	before  tcpProgress
	// progress is progressOf; tests play a session.
	progress func(sshSession) (tcpProgress, bool)
}

func (r *sshReplies) tunnelUp() {
	// What was sent before the tunnel must not count. Usually it has all arrived within a
	// moment; on a connection that is never quiet, what is under way is counted instead.
	waitUntil(settleWait, func() bool {
		var ok bool
		r.before, ok = r.progress(r.ssh)
		return !ok || r.before.inFlight == 0
	})
}

func (r *sshReplies) reach() bool {
	if r.visible {
		var now tcpProgress
		alive := true
		arrived := waitUntil(reachWait, func() bool {
			now, alive = r.progress(r.ssh)
			return !alive || now.acked > r.before.acked+r.before.inFlight
		})
		if arrived || !alive {
			return alive
		}
		if now != r.before || now.inFlight > 0 {
			return false // something was sent and not acknowledged
		}
	}
	source, ok := sourceToward(r.ssh.client)
	return ok && source == r.source
}

// waitUntil asks done until it says yes, for at most d or until the user quits.
func waitUntil(d time.Duration, done func() bool) bool {
	ctx, cancel := context.WithTimeout(appCtx, d)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
	return true
}
