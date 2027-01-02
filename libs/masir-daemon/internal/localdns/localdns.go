// Package localdns is Masir's loopback DNS endpoint. The OS resolver points at
// it, and it forwards queries into the Xray TUN DNS endpoint, keeping the
// existing DoH/proxy/IPv4 policy in one place. Other VPNs (Tailscale) that read
// the OS resolver as their base config then forward non-tailnet queries here
// over loopback, which avoids their interface-bound upstream path.
package localdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	corelocaldns "github.com/Gozargah/Masir/libs/masir-core/localdns"
	"github.com/miekg/dns"
)

// Address returns the loopback address the local resolver listens on.
func Address() string { return corelocaldns.Address() }

// ListenAddress is Address with the standard DNS port.
func ListenAddress() string { return corelocaldns.ListenAddress() }

// Endpoint returns the DNS endpoint inside Xray's TUN for gateway, the TUN's
// gateway address plus one (e.g. 198.18.0.1/30 -> 198.18.0.2:53).
func Endpoint(gateway string) (string, error) {
	prefix, err := netip.ParsePrefix(gateway)
	if err != nil || !prefix.Addr().Is4() {
		return "", fmt.Errorf("tun gateway %q must be an IPv4 CIDR", gateway)
	}
	addr := prefix.Addr().As4()
	for i := len(addr) - 1; i >= 0; i-- {
		addr[i]++
		if addr[i] != 0 {
			break
		}
	}
	next := netip.AddrFrom4(addr)
	if !prefix.Contains(next) {
		return "", fmt.Errorf("tun gateway %q has no next address for the TUN DNS endpoint", gateway)
	}
	return net.JoinHostPort(next.String(), "53"), nil
}

// Server is a running loopback DNS listener.
type Server struct {
	mu     sync.Mutex
	closed bool
	udp    *dns.Server
	tcp    *dns.Server
	cancel context.CancelFunc // ends the lookups still waiting for an answer
}

// Check verifies that the local resolver can bind both UDP and TCP on listen.
func Check(listen string) error {
	pc, err := net.ListenPacket("udp", listen)
	if err != nil {
		return fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	_ = pc.Close()
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	return ln.Close()
}

// Lookup answers a query, or fails.
type Lookup func(context.Context, *dns.Msg) (*dns.Msg, error)

// Start binds UDP and TCP on listen and forwards every query to upstream. Unless it is nil,
// wrap gets that lookup and returns the one to use; see package signin.
func Start(listen, upstream string, wrap func(Lookup) Lookup) (*Server, error) {
	lookup := func(ctx context.Context, req *dns.Msg) (*dns.Msg, error) { return forward(ctx, req, upstream) }
	if wrap != nil {
		lookup = wrap(lookup)
	}
	pc, err := net.ListenPacket("udp", listen)
	if err != nil {
		return nil, fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		resp, err := lookup(ctx, req)
		if err != nil {
			msg := new(dns.Msg)
			msg.SetRcode(req, dns.RcodeServerFailure)
			_ = w.WriteMsg(msg)
			return
		}
		resp.Id = req.Id
		_ = w.WriteMsg(resp)
	})
	udpReady, tcpReady := make(chan struct{}), make(chan struct{})
	udpErr, tcpErr := make(chan error, 1), make(chan error, 1)
	s := &Server{
		udp:    &dns.Server{PacketConn: pc, Handler: handler, NotifyStartedFunc: func() { close(udpReady) }},
		tcp:    &dns.Server{Listener: ln, Handler: handler, NotifyStartedFunc: func() { close(tcpReady) }},
		cancel: cancel,
	}
	go func() { udpErr <- s.udp.ActivateAndServe() }()
	go func() { tcpErr <- s.tcp.ActivateAndServe() }()
	wait := func(ready <-chan struct{}, errc <-chan error) error {
		select {
		case <-ready:
			return nil
		case err := <-errc:
			if err == nil {
				return errors.New("stopped before starting")
			}
			return err
		}
	}
	udpStartErr := wait(udpReady, udpErr)
	tcpStartErr := wait(tcpReady, tcpErr)
	if udpStartErr != nil || tcpStartErr != nil {
		// Both goroutines have either started or returned; release both
		// listeners so a failed start cannot leave port 53 bound.
		cancel()
		_ = s.udp.Shutdown()
		_ = s.tcp.Shutdown()
		_ = pc.Close()
		_ = ln.Close()
		if udpStartErr != nil {
			return nil, fmt.Errorf("local DNS UDP %s: %w", listen, udpStartErr)
		}
		return nil, fmt.Errorf("local DNS TCP %s: %w", listen, tcpStartErr)
	}
	return s, nil
}

// lookupTimeout is a little more than Xray's own, so that its answer still counts.
const lookupTimeout = 9 * time.Second

func forward(ctx context.Context, req *dns.Msg, upstream string) (*dns.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	resp, err := exchange(ctx, "udp", req, upstream)
	if err == nil && resp != nil && !resp.Truncated {
		return resp, nil
	}
	// Retry over TCP for truncated answers and when the UDP exchange failed.
	resp, err2 := exchange(ctx, "tcp", req, upstream)
	if err2 != nil {
		if err != nil {
			return nil, errors.Join(err, err2)
		}
		return nil, err2
	}
	return resp, nil
}

// exchange asks upstream once, and gives up as soon as ctx ends: the DNS client itself
// only looks at the context's deadline.
func exchange(ctx context.Context, network string, req *dns.Msg, upstream string) (*dns.Msg, error) {
	client := &dns.Client{Net: network, Timeout: lookupTimeout}
	conn, err := client.DialContext(ctx, upstream)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	resp, _, err := client.ExchangeWithConnContext(ctx, req, conn)
	return resp, err
}

// Close stops both listeners. A failure leaves closed false so a later call
// can retry cleanup.
//
// A DNS server's shutdown waits for every lookup it still handles, and one through a slow
// proxy server takes seconds. The person who turned masir off would wait for it, so those
// lookups end first.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if s.cancel != nil {
		s.cancel()
	}
	var errs []error
	if s.udp != nil {
		var closeConn func() error
		if s.udp.PacketConn != nil {
			closeConn = s.udp.PacketConn.Close
		}
		if err := shutdownDNS(s.udp, closeConn); err != nil {
			errs = append(errs, err)
		}
	}
	if s.tcp != nil {
		var closeLn func() error
		if s.tcp.Listener != nil {
			closeLn = s.tcp.Listener.Close
		}
		if err := shutdownDNS(s.tcp, closeLn); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	s.closed = true
	return nil
}

func shutdownDNS(srv *dns.Server, closer func() error) error {
	err := srv.Shutdown()
	if err == nil {
		return nil
	}
	var closeErr error
	if closer != nil {
		if cerr := closer(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			closeErr = cerr
		}
	}
	if strings.Contains(err.Error(), "server not started") {
		return closeErr
	}
	return errors.Join(err, closeErr)
}
