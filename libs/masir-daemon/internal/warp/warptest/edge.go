package warptest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/apernet/quic-go"
	"github.com/apernet/quic-go/http3"
	"github.com/apernet/quic-go/quicvarint"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/proxy/wireguard"
	"golang.org/x/net/http2"
)

const (
	// draftDatagrams is the setting Cloudflare announces its HTTP/3 datagrams with.
	draftDatagrams = 0x276
	edgeAddress    = "172.16.0.1"
	mtu            = 1280
)

// Peer is the WARP side: an endpoint that takes a device's packets over HTTP/3 and over
// HTTP/2 the way Cloudflare's does, and leads every connection in them to the trace page.
type Peer struct {
	Device warp.Device // registered with this peer
	udp    int
	tcp    int
	site   string

	mu    sync.Mutex
	known map[string]bool // public keys of devices, PKIX in base64
}

// NewPeer starts the endpoint. Start it, and every Server, before the Xray under test:
// Xray's dialer is one per process and belongs to the last started.
func NewPeer(t testing.TB) *Peer {
	t.Helper()
	device, public := newDevice()
	cert, endpointKey := certificate()
	device.EndpointKey = endpointKey
	p := &Peer{Device: device, site: trace(t, ExitIP, "on"), known: map[string]bool{public: true}}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert, VerifyPeerCertificate: p.verify}
	p.serveHTTP3(t, config.Clone())
	p.serveHTTP2(t, config.Clone())
	return p
}

// PublicKeyJSON is the endpoint's key the way Cloudflare's registration service gives it.
func (p *Peer) PublicKeyJSON() string {
	der := must(base64.StdEncoding.DecodeString(p.Device.EndpointKey))
	return string(must(json.Marshal(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))))
}

// Know lets a device in. Cloudflare does the same when one is registered.
func (p *Peer) Know(publicKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known[publicKey] = true
}

// Forget refuses every device from its next connection on.
func (p *Peer) Forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.known)
}

func (p *Peer) verify(raw [][]byte, _ [][]*x509.Certificate) error {
	cert, err := x509.ParseCertificate(raw[0])
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.known[base64.StdEncoding.EncodeToString(cert.RawSubjectPublicKeyInfo)] {
		return errors.New("not a registered device")
	}
	return nil
}

func (p *Peer) serveHTTP3(t testing.TB, config *tls.Config) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	p.udp = conn.LocalAddr().(*net.UDPAddr).Port
	server := &http3.Server{
		TLSConfig: http3.ConfigureTLSConfig(config), QUICConfig: &quic.Config{EnableDatagrams: true},
		AdditionalSettings: map[uint64]uint64{draftDatagrams: 1},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect || r.Proto != "cf-connect-ip" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			str, err := w.(http3.HTTPStreamer).HTTPStream()
			if err != nil {
				return
			}
			ctx := r.Context()
			p.carry(ctx, func() ([]byte, error) {
				b, err := str.ReceiveDatagram(ctx)
				if err != nil || len(b) == 0 {
					return nil, err
				}
				return b[1:], nil // after the context ID, which is 0
			}, func(packet []byte) error { return str.SendDatagram(append([]byte{0}, packet...)) })
		}),
	}
	go func() { _ = server.Serve(conn) }()
	t.Cleanup(func() { _ = server.Close(); _ = conn.Close() })
}

func (p *Peer) serveHTTP2(t testing.TB, config *tls.Config) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p.tcp = l.Addr().(*net.TCPAddr).Port
	config.NextProtos = []string{http2.NextProtoTLS}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Cf-Connect-Proto") != "cf-connect-ip" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		capsules := http3.NewCapsuleParser(r.Body)
		p.carry(r.Context(), func() ([]byte, error) {
			kind, body, err := capsules.Next()
			if err != nil {
				return nil, err
			}
			packet, err := io.ReadAll(body)
			if kind != 0 {
				packet = nil // not a packet
			}
			return packet, err
		}, func(packet []byte) error {
			capsule := quicvarint.Append(quicvarint.Append(nil, 0), uint64(len(packet)))
			if _, err := w.Write(append(capsule, packet...)); err != nil {
				return err
			}
			w.(http.Flusher).Flush()
			return nil
		})
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				secure := tls.Server(conn, config)
				if secure.Handshake() == nil {
					(&http2.Server{}).ServeConn(secure, &http2.ServeConnOpts{Handler: handler})
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
}

// carry gives one tunnel a network stack of its own, as two tunnels of one device use the
// same address.
func (p *Peer) carry(ctx context.Context, receive func() ([]byte, error), send func([]byte) error) {
	dev, _, err := wireguard.CreateNetTUN(ctx, []netip.Addr{netip.MustParseAddr(edgeAddress)}, nil, mtu, (*visits)(p))
	if err != nil {
		return
	}
	sent := make(chan struct{})
	defer func() {
		_ = dev.Close()
		<-sent // the response ends with the handler
	}()
	go func() {
		defer close(sent)
		packet, size := make([]byte, mtu), []int{0}
		for {
			if _, err := dev.Read([][]byte{packet}, size, 0); err != nil {
				return
			}
			if send(packet[:size[0]]) != nil {
				return
			}
		}
	}()
	for {
		packet, err := receive()
		if err != nil {
			return
		}
		if len(packet) > 0 {
			_, _ = dev.Write([][]byte{packet}, 0)
		}
	}
}

// visits takes the connections that come out of a tunnel.
type visits Peer

func (v *visits) HandleConnection(conn xnet.Conn, dest xnet.Destination) {
	defer conn.Close()
	if dest.Network != xnet.Network_TCP {
		return
	}
	site, err := net.Dial("tcp", v.site)
	if err != nil {
		return
	}
	join(conn, site)
}

// join copies both ways until either side ends.
func join(a, b net.Conn) {
	done := make(chan struct{}, 2)
	for _, pair := range [][2]net.Conn{{a, b}, {b, a}} {
		go func() {
			_, _ = io.Copy(pair[0], pair[1])
			done <- struct{}{}
		}()
	}
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}

// NewDevice is a device that no peer knows.
func NewDevice() warp.Device {
	d, _ := newDevice()
	return d
}

func newDevice() (d warp.Device, publicKey string) {
	key := newKey()
	_, endpointKey := certificate()
	return warp.Device{
		ID: "test-device", Token: "test-token", PrivateKey: privateDER(key), EndpointKey: endpointKey,
		Endpoint: Endpoint, Addresses: []string{"172.16.0.2/32"}, Registered: time.Unix(1_700_000_000, 0).UTC(),
	}, publicDER(key)
}

func certificate() (cert tls.Certificate, publicKey string) {
	key := newKey()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der := must(x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, publicDER(key)
}

func newKey() *ecdsa.PrivateKey { return must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader)) }

func privateDER(key *ecdsa.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(must(x509.MarshalPKCS8PrivateKey(key)))
}

func publicDER(key *ecdsa.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(must(x509.MarshalPKIXPublicKey(&key.PublicKey)))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
