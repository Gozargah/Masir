// Package warptest plays the network behind an exit hop on loopback, so its tests need no
// internet: a proxy server, and a WARP endpoint that only the proxy server can reach.
package warptest

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"
	_ "github.com/xtls/xray-core/main/distro/all" // registers all protocols/transports
)

const (
	// Endpoint is where the device believes WARP is. The address is reserved for
	// documentation, so nothing answers there: a packet gets to the peer only when a Server
	// carried it.
	Endpoint = "192.0.2.1"
	// Site is an address both ends serve a trace page at, each with its own answer.
	Site = "http://203.0.113.9/cdn-cgi/trace"
	// API is where a Server's registration service is. Only a Server leads there.
	API = "http://203.0.113.9/api"
	// ExitIP and ServerIP are what the trace page calls the visitor at either end.
	ExitIP, ServerIP = "198.51.100.7", "198.51.100.200"
	userID           = "5b2f7f0e-6a47-4b0c-9d3e-0c9a6c1d7e11"
)

// Server is a proxy server. It carries the device's packets to the peer, and everything else
// to a site that shows the server's own address.
type Server struct {
	Outbound json.RawMessage // reaches the server from the Xray under test

	udp, tcp         atomic.Int64
	dropUDP, dropTCP atomic.Bool
	api              atomic.Pointer[http.Handler]
	inst             *core.Instance

	mu    sync.Mutex
	conns map[net.Conn]struct{} // TCP to the peer
}

// Stop takes the server down, with every connection through it.
func (s *Server) Stop() { _ = s.inst.Close() }

// Packets is how many datagrams the server was given for WARP: the hop over HTTP/3.
func (s *Server) Packets() int64 { return s.udp.Load() }

// Streams is how many TCP connections it was given for WARP: the hop over HTTP/2.
func (s *Server) Streams() int64 { return s.tcp.Load() }

// DropUDP makes it a server that carries TCP only.
func (s *Server) DropUDP(drop bool) { s.dropUDP.Store(drop) }

// DropWARP makes it a server that WARP can't be reached from in any way.
func (s *Server) DropWARP(drop bool) {
	s.dropUDP.Store(drop)
	s.dropTCP.Store(drop)
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// Serve answers requests to API.
func (s *Server) Serve(h http.Handler) { s.api.Store(&h) }

// NewServer is a VLESS server, which carries TCP and UDP.
func NewServer(t testing.TB, peer *Peer) *Server {
	t.Helper()
	return newServer(t, peer, vless)
}

// NewVisionServer is a VLESS server with Xray's Vision flow, as most are. The client's side of
// it refuses UDP to port 443.
func NewVisionServer(t testing.TB, peer *Peer) *Server {
	t.Helper()
	return newServer(t, peer, vision)
}

// NewHTTPServer is a plain HTTP proxy, which has no way to carry UDP.
func NewHTTPServer(t testing.TB, peer *Peer) *Server {
	t.Helper()
	return newServer(t, peer, plainHTTP)
}

func vless(port int) (in, out string) {
	return fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":%q}],"decryption":"none"}}`, port, userID),
		fmt.Sprintf(`{"protocol":"vless","settings":{"address":"127.0.0.1","port":%d,"id":%q,"encryption":"none"}}`, port, userID)
}

func vision(port int) (in, out string) {
	cert, _ := certificate()
	key := must(x509.MarshalPKCS8PrivateKey(cert.PrivateKey))
	lines := func(kind string, der []byte) string {
		text, _ := json.Marshal([]string{string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))})
		return string(text)
	}
	const flow = "xtls-rprx-vision"
	return fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":%q,"flow":%q}],"decryption":"none"},
			"streamSettings":{"security":"tls","tlsSettings":{"certificates":[{"certificate":%s,"key":%s}]}}}`,
			port, userID, flow, lines("CERTIFICATE", cert.Certificate[0]), lines("PRIVATE KEY", key)),
		fmt.Sprintf(`{"protocol":"vless","settings":{"address":"127.0.0.1","port":%d,"id":%q,"flow":%q,"encryption":"none"},
			"streamSettings":{"security":"tls","tlsSettings":{"serverName":"server.example.com","pinnedPeerCertSha256":"%x"}}}`,
			port, userID, flow, sha256.Sum256(cert.Certificate[0]))
}

func plainHTTP(port int) (in, out string) {
	return fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"http","settings":{}}`, port),
		fmt.Sprintf(`{"protocol":"http","settings":{"address":"127.0.0.1","port":%d}}`, port)
}

func newServer(t testing.TB, peer *Peer, protocol func(port int) (in, out string)) *Server {
	t.Helper()
	s := &Server{conns: map[net.Conn]struct{}{}}
	datagrams, streams := s.relayUDP(t, peer.udp), s.relayTCP(t, peer.tcp)
	in, out := protocol(freeTCP(t))
	redirect := func(tag, to string) string {
		return fmt.Sprintf(`{"tag":%q,"protocol":"freedom","settings":{"redirect":%q,"firewall":[{"action":"allow"}]}}`, tag, to)
	}
	s.inst = start(t, fmt.Sprintf(`{"log":{"loglevel":"none"},"inbounds":[%s],"outbounds":[%s,%s,%s],
		"routing":{"rules":[{"network":"udp","ip":[%q],"port":8443,"outboundTag":"udp"},{"network":"tcp","ip":[%q],"port":443,"outboundTag":"tcp"}]}}`,
		in, redirect("site", s.site(t)), redirect("udp", datagrams), redirect("tcp", streams), Endpoint, Endpoint))
	s.Outbound = json.RawMessage(out)
	return s
}

func (s *Server) site(t testing.TB) string {
	t.Helper()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := s.api.Load(); h != nil && strings.HasPrefix(r.URL.Path, "/api/") {
			http.StripPrefix("/api", *h).ServeHTTP(w, r)
			return
		}
		tracePage(w, ServerIP, "off")
	}))
	t.Cleanup(web.Close)
	return web.Listener.Addr().String()
}

func tracePage(w http.ResponseWriter, ip, on string) {
	fmt.Fprintf(w, "fl=1\nip=%s\nloc=NL\nwarp=%s\n", ip, on)
}

// relayUDP counts the datagrams on their way to the peer.
func (s *Server) relayUDP(t testing.TB, to int) string {
	t.Helper()
	in, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	flows := map[string]*net.UDPConn{}
	t.Cleanup(func() {
		_ = in.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range flows {
			_ = c.Close()
		}
	})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := in.ReadFromUDP(buf)
			if err != nil {
				return
			}
			s.udp.Add(1)
			if s.dropUDP.Load() {
				continue
			}
			mu.Lock()
			out := flows[from.String()]
			if out == nil {
				if out, err = net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: to}); err != nil {
					mu.Unlock()
					return
				}
				flows[from.String()] = out
				go func() {
					back := make([]byte, 4096)
					for {
						n, err := out.Read(back)
						if err != nil {
							return
						}
						if !s.dropUDP.Load() {
							_, _ = in.WriteToUDP(back[:n], from)
						}
					}
				}()
			}
			mu.Unlock()
			_, _ = out.Write(buf[:n])
		}
	}()
	return in.LocalAddr().String()
}

// relayTCP counts the connections on their way to the peer.
func (s *Server) relayTCP(t testing.TB, to int) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = l.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for c := range s.conns {
			_ = c.Close()
		}
	})
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			s.tcp.Add(1)
			go func() {
				s.mu.Lock()
				s.conns[in] = struct{}{}
				s.mu.Unlock()
				defer func() {
					_ = in.Close()
					s.mu.Lock()
					delete(s.conns, in)
					s.mu.Unlock()
				}()
				if s.dropTCP.Load() {
					return
				}
				if out, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", to)); err == nil {
					join(in, out)
				}
			}()
		}
	}()
	return l.Addr().String()
}

// trace serves Cloudflare's trace page and returns its address.
func trace(t testing.TB, ip, on string) string {
	t.Helper()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tracePage(w, ip, on)
	}))
	t.Cleanup(web.Close)
	return web.Listener.Addr().String()
}

func start(t testing.TB, config string) *core.Instance {
	t.Helper()
	cfg, err := serial.LoadJSONConfig(bytes.NewReader([]byte(config)))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func freeTCP(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// RealServer is a proxy server on this machine that uses its real internet connection, for
// the live test.
type RealServer struct {
	Outbound json.RawMessage
	inst     *core.Instance
}

// NewRealServer carries TCP and UDP.
func NewRealServer(t testing.TB) RealServer { return realServer(t, vless, "freedom") }

// NewRealServerWithoutUDP carries TCP and drops UDP, as many servers are set to do.
func NewRealServerWithoutUDP(t testing.TB) RealServer { return realServer(t, vless, "blackhole") }

// NewRealHTTPServer is a plain HTTP proxy.
func NewRealHTTPServer(t testing.TB) RealServer { return realServer(t, plainHTTP, "freedom") }

func realServer(t testing.TB, protocol func(port int) (in, out string), udp string) RealServer {
	t.Helper()
	in, out := protocol(freeTCP(t))
	inst := start(t, fmt.Sprintf(`{"log":{"loglevel":"none"},"stats":{},
		"policy":{"system":{"statsOutboundUplink":true,"statsOutboundDownlink":true}},
		"inbounds":[%s],
		"outbounds":[{"tag":"site","protocol":"freedom"},{"tag":"udp","protocol":%q},{"tag":"tcp","protocol":"freedom"}],
		"routing":{"rules":[{"network":"udp","outboundTag":"udp"},{"network":"tcp","ip":["162.159.198.0/24"],"outboundTag":"tcp"}]}}`, in, udp))
	return RealServer{Outbound: json.RawMessage(out), inst: inst}
}

// UDP is how many bytes of UDP it has carried, both ways.
func (s RealServer) UDP() int64 { return s.carried("udp") }

// WARP is how many bytes of TCP it has carried to and from WARP's endpoint.
func (s RealServer) WARP() int64 { return s.carried("tcp") }

func (s RealServer) carried(tag string) int64 {
	var n int64
	for _, dir := range []string{"uplink", "downlink"} {
		if c := s.inst.Stats.GetCounter("outbound>>>" + tag + ">>>traffic>>>" + dir); c != nil {
			n += c.Value()
		}
	}
	return n
}
