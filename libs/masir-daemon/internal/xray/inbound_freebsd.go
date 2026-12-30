package xray

import (
	"context"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// noteInbound records whether the tunnel that just came up can leave alone the connections
// that others open to this machine. Xray's TUN does that (patches/xray-tun-freebsd-replies.patch)
// and refuses to start where it can't for TCP. The rest is said here.
func noteInbound(ctx context.Context) {
	state := inboundState(pfOutput(ctx), canWatchUDP, refusedInTunnel)
	switch state {
	case paths.InboundNoUDP:
		log.Print("UDP services of this machine won't answer clients on other networks while the tunnel runs: /dev/bpf can't be opened")
	case paths.InboundPFState:
		log.Print("pf ends connections from other networks while the tunnel runs: its states are bound to an interface, and it blocks the answers on the tunnel's. Add `pass out quick on masir0 no state` to its rules")
	}
	// The directory is root's own, made for the socket. The daemon's umask is strict, and
	// anyone may run `masir doctor`.
	err := os.WriteFile(paths.InboundFile, []byte(state+"\n"), 0o644)
	if err == nil {
		err = os.Chmod(paths.InboundFile, 0o644)
	}
	if err != nil {
		log.Printf("say whether connections from outside work: %v", err)
	}
}

func inboundState(pfRules string, watchUDP func() error, refused func() bool) string {
	switch {
	// An answer leaves this machine twice, through the TUN's interface and the network's. A
	// state covers both unless it is bound to one of them.
	case strings.Contains(pfRules, "if-bound") && refused():
		return paths.InboundPFState
	case watchUDP() != nil:
		return paths.InboundNoUDP
	}
	return paths.InboundOK
}

// pfOutput returns pf's rules, or nothing when it is off.
func pfOutput(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	info, err := exec.CommandContext(ctx, "pfctl", "-s", "info").Output()
	if err != nil || !strings.Contains(string(info), "Status: Enabled") {
		return ""
	}
	rules, _ := exec.CommandContext(ctx, "pfctl", "-s", "rules").Output()
	return string(rules)
}

func canWatchUDP() error {
	f, err := os.OpenFile("/dev/bpf", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// refusedInTunnel sends a packet of a TCP connection that doesn't exist into the tunnel, from
// the address that connections from outside come to, and reports whether a firewall refuses
// it there. Xray drops it: it answers nobody.
func refusedInTunnel() bool {
	to := netip.MustParseAddr("198.51.100.1") // reserved for documentation
	from, err := addressOutside(to)
	if err != nil {
		return false
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.IPPROTO_RAW)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	if unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_HDRINCL, 1) != nil {
		return false
	}
	err = unix.Sendto(fd, strayPacket(from, to), 0, &unix.SockaddrInet4{Addr: to.As4()})
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EHOSTUNREACH)
}

// addressOutside is the address this machine has on the way to a host outside the tunnel.
func addressOutside(to netip.Addr) (netip.Addr, error) {
	dialer := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) {
			err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SETFIB, systemdns.EscapeFIB)
		}); cerr != nil {
			return cerr
		}
		return err
	}}
	conn, err := dialer.Dial("udp4", netip.AddrPortFrom(to, 9).String())
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), nil
}

// strayPacket acknowledges data on a connection from port 1, where nothing listens. Its TCP
// checksum is wrong, so nobody could take it for a real one either.
func strayPacket(from, to netip.Addr) []byte {
	b := make([]byte, 40)
	b[0], b[8], b[9] = 0x45, 64, unix.IPPROTO_TCP
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	copy(b[12:], from.AsSlice())
	copy(b[16:], to.AsSlice())
	b[21], b[23] = 1, 9
	b[32], b[33] = 5<<4, 0x10
	return b
}
