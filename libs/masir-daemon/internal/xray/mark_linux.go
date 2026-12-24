package xray

import (
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	"github.com/xtls/xray-core/transport/internet"
)

// Xray's own sockets carry a mark, so that the lookups of proxy server names pass the
// firewall rule that keeps every other lookup inside the tunnel.
func init() {
	_ = internet.RegisterDialerController(func(_, _ string, conn syscall.RawConn) error {
		return conn.Control(func(fd uintptr) {
			// Only the privileged daemon may set it, and only that one adds the rule.
			_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, systemdns.SocketMark)
		})
	})
}
