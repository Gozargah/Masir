package xray

import (
	"net"
	"net/netip"
	"os"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	"github.com/xtls/xray-core/transport/internet"
	"golang.org/x/sys/unix"
)

const probesAvoidTun = true

// configureProbeInterface keeps the helper's sockets out of the TUN named tunName, and
// reports whether it does. A FreeBSD socket can't be bound to an interface; it uses the
// routing table that Xray keeps for its own connections, which has no way into the TUN.
// Without the TUN that table is empty, so a connection fails rather than go elsewhere.
func configureProbeInterface(tunName string) (bool, error) {
	if tunName == "" {
		return false, nil
	}
	if _, err := net.InterfaceByName(tunName); err != nil {
		return false, errProbeTunMissing
	}
	return true, internet.RegisterDialerController(func(_, address string, conn syscall.RawConn) error {
		if to, err := netip.ParseAddrPort(address); err == nil && to.Addr().Unmap().IsLoopback() {
			return nil // that table has no way to this computer itself
		}
		if _, err := net.InterfaceByName(tunName); err != nil {
			// Nothing was measured yet, so the daemon can start over with the TUN there is by then.
			os.Exit(probeTunMissingExit)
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
