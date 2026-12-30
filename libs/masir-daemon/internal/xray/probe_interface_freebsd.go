package xray

import (
	"net"
	"net/netip"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	"github.com/xtls/xray-core/transport/internet"
	"golang.org/x/sys/unix"
)

// configureProbeInterface keeps a latency test out of the running TUN, or it would measure
// the way through the selected server. A FreeBSD socket can't be bound to an interface; it
// uses the routing table that Xray keeps for its own connections.
func configureProbeInterface(tunName string) error {
	if tunName == "" {
		return nil
	}
	if _, err := net.InterfaceByName(tunName); err != nil {
		return errProbeTunMissing
	}
	return internet.RegisterDialerController(func(_, address string, conn syscall.RawConn) error {
		if to, err := netip.ParseAddrPort(address); err == nil && to.Addr().Unmap().IsLoopback() {
			return nil // that table has no way to this computer itself
		}
		var err error
		if cerr := conn.Control(func(fd uintptr) {
			err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SETFIB, systemdns.EscapeFIB)
		}); cerr != nil {
			return cerr
		}
		return err
	})
}
