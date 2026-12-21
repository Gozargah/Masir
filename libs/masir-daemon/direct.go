package daemon

import (
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// DirectControl returns a net.Dialer.Control that keeps direct sockets out of
// a running Masir TUN. It returns nil when no Masir TUN is on the default route.
func DirectControl() func(network, address string, c syscall.RawConn) error {
	return xray.AutoDirectControl()
}
