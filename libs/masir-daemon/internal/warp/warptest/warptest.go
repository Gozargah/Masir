// Package warptest plays the network behind an exit hop on loopback, so its tests need no
// internet: a proxy server, and a WARP peer that only the proxy server can reach.
package warptest

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"
	_ "github.com/xtls/xray-core/main/distro/all" // registers all protocols/transports
)

const (
	// Endpoint is where the device believes WARP is. The address is reserved for
	// documentation, so nothing answers there: a packet gets to the peer only when a Server
	// carried it.
	Endpoint = "192.0.2.1:2408"
	// Site is an address both ends serve a trace page at, each with its own answer.
	Site = "http://203.0.113.9/cdn-cgi/trace"
	// API is where a Server's registration service is. Only a Server leads there.
	API = "http://203.0.113.9/api"
	// ExitIP and ServerIP are what the trace page calls the visitor at either end.
	ExitIP, ServerIP = "198.51.100.7", "198.51.100.200"
	userID           = "5b2f7f0e-6a47-4b0c-9d3e-0c9a6c1d7e11"
)

// Peer is the WARP side.
type Peer struct {
	Device warp.Device // registered with this peer
	port   int
}

// NewPeer starts a WireGuard peer in Xray's own stack. Start it, and every Server, before
// the Xray under test: Xray's dialer is one per process and belongs to the last started.
func NewPeer(t testing.TB) *Peer {
	t.Helper()
	private, public := keys(t)
	peerPrivate, peerPublic := keys(t)
	port := freeUDP(t)
	p := &Peer{port: port, Device: warp.Device{
		ID: "test-device", Token: "test-token", PrivateKey: private, PeerKey: peerPublic,
		Endpoint: Endpoint, Addresses: []string{"172.16.0.2/32"}, Reserved: []byte{1, 2, 3},
		Registered: time.Unix(1_700_000_000, 0).UTC(),
	}}
	start(t, fmt.Sprintf(`{"log":{"loglevel":"none"},
		"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"wireguard","settings":{
			"secretKey":%q,"mtu":1280,"address":["172.16.0.1/32"],"peers":[{"publicKey":%q,"allowedIPs":["0.0.0.0/0","::/0"]}]}}],
		"outbounds":[{"protocol":"freedom","settings":{"redirect":%q,"firewall":[{"action":"allow"}]}}]}`,
		port, peerPrivate, public, trace(t, ExitIP, "on")))
	return p
}

// Server is a proxy server. It sends the device's packets to the peer, and everything else
// to a site that shows the server's own address.
type Server struct {
	Outbound json.RawMessage // reaches the server from the Xray under test
	packets  atomic.Int64
	dropUDP  atomic.Bool
	api      atomic.Pointer[http.Handler]
	inst     *core.Instance
}

// Stop takes the server down, with every connection through it.
func (s *Server) Stop() { _ = s.inst.Close() }

// Packets is how many datagrams the server carried towards WARP.
func (s *Server) Packets() int64 { return s.packets.Load() }

// DropUDP makes it a server that carries TCP only.
func (s *Server) DropUDP(drop bool) { s.dropUDP.Store(drop) }

// Serve answers requests to API.
func (s *Server) Serve(h http.Handler) { s.api.Store(&h) }

func NewServer(t testing.TB, peer *Peer) *Server {
	t.Helper()
	s := &Server{}
	relay := s.relay(t, peer.port)
	port := freeTCP(t)
	s.inst = start(t, fmt.Sprintf(`{"log":{"loglevel":"none"},
		"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":%q}],"decryption":"none"}}],
		"outbounds":[
			{"tag":"site","protocol":"freedom","settings":{"redirect":%q,"firewall":[{"action":"allow"}]}},
			{"tag":"warp","protocol":"freedom","settings":{"redirect":%q,"firewall":[{"action":"allow"}]}}],
		"routing":{"rules":[{"network":"udp","ip":["192.0.2.1"],"port":2408,"outboundTag":"warp"}]}}`,
		port, userID, s.site(t), relay))
	s.Outbound = json.RawMessage(fmt.Sprintf(
		`{"protocol":"vless","settings":{"address":"127.0.0.1","port":%d,"id":%q,"encryption":"none"}}`, port, userID))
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

// relay counts the datagrams on their way to the peer.
func (s *Server) relay(t testing.TB, to int) string {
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
			s.packets.Add(1)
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

func keys(t testing.TB) (private, public string) {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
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

func freeUDP(t testing.TB) int {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// RealServer is a proxy server on this machine that uses its real internet connection, for
// the live test. udp is how many bytes of UDP it has carried.
func RealServer(t testing.TB) (outbound json.RawMessage, udp func() int64) {
	t.Helper()
	port := freeTCP(t)
	inst := start(t, fmt.Sprintf(`{"log":{"loglevel":"none"},"stats":{},
		"policy":{"system":{"statsOutboundUplink":true,"statsOutboundDownlink":true}},
		"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":%q}],"decryption":"none"}}],
		"outbounds":[{"tag":"tcp","protocol":"freedom"},{"tag":"udp","protocol":"freedom"}],
		"routing":{"rules":[{"network":"udp","outboundTag":"udp"}]}}`, port, userID))
	return json.RawMessage(fmt.Sprintf(
			`{"protocol":"vless","settings":{"address":"127.0.0.1","port":%d,"id":%q,"encryption":"none"}}`, port, userID)),
		func() int64 {
			var n int64
			for _, dir := range []string{"uplink", "downlink"} {
				if c := inst.Stats.GetCounter("outbound>>>udp>>>traffic>>>" + dir); c != nil {
					n += c.Value()
				}
			}
			return n
		}
}
