package server

import (
	"context"
	"net"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// directDial connects directly, keeping the socket out of a running Masir TUN.
// Without binding, a "direct" request follows the default route into the TUN,
// re-enters Xray and is only saved when the anti-loop process lookup succeeds.
// TUN state is read on each dial so clients do not need rebuilding when it changes.
func (s *Server) directDial(ctx context.Context, network, addr string) (net.Conn, error) {
	return s.directDialTimeout(15*time.Second)(ctx, network, addr)
}

func (s *Server) directDialTimeout(timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: timeout}
		if control := xray.DirectControl(s.probeTunName()); control != nil {
			d.Control = control
		}
		return d.DialContext(ctx, network, addr)
	}
}
