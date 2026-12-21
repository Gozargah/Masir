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
// gateway address plus one (e.g. 10.10.20.1/24 -> 10.10.20.2:53).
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

// Start binds UDP and TCP on listen and forwards every query to upstream.
func Start(listen, upstream string) (*Server, error) {
	pc, err := net.ListenPacket("udp", listen)
	if err != nil {
		return nil, fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("local DNS %s unavailable: %w", listen, err)
	}
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		resp, err := forward(req, upstream)
		if err != nil {
			msg := new(dns.Msg)
			msg.SetRcode(req, dns.RcodeServerFailure)
			_ = w.WriteMsg(msg)
			return
		}
		resp.Id = req.Id
		_ = w.WriteMsg(resp)
	})
	s := &Server{
		udp: &dns.Server{PacketConn: pc, Handler: handler},
		tcp: &dns.Server{Listener: ln, Handler: handler},
	}
	go func() { _ = s.udp.ActivateAndServe() }()
	go func() { _ = s.tcp.ActivateAndServe() }()
	return s, nil
}

func forward(req *dns.Msg, upstream string) (*dns.Msg, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	udp := &dns.Client{Net: "udp", Timeout: 5 * time.Second}
	resp, _, err := udp.ExchangeContext(ctx, req, upstream)
	if err == nil && resp != nil && !resp.Truncated {
		return resp, nil
	}
	// Retry over TCP for truncated answers and when the UDP exchange failed.
	tcp := &dns.Client{Net: "tcp", Timeout: 5 * time.Second}
	resp, _, err2 := tcp.ExchangeContext(ctx, req, upstream)
	if err2 != nil {
		if err != nil {
			return nil, errors.Join(err, err2)
		}
		return nil, err2
	}
	return resp, nil
}

// Close stops both listeners.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var errs []error
	if s.udp != nil {
		if err := s.udp.Shutdown(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.tcp != nil {
		if err := s.tcp.Shutdown(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
