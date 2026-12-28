// Package warp keeps the Cloudflare WARP device masird uses as an exit hop: how it is
// registered, where its keys are, and the Xray outbound it becomes.
//
// The device speaks MASQUE, which carries its packets over HTTP/3 or over HTTP/2. HTTP/3 is
// UDP and the faster one. HTTP/2 is TCP, for a server that carries nothing else.
//
// Cloudflare's registration service is not a published API. Everything it answered is
// saved, so a change there stops new registrations and not the devices that exist.
package warp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// File is the device's file in the daemon's directory. It holds keys, so it is not part
// of the settings, which clients read.
const File = "warp.json"

const (
	// serverName is the name Cloudflare's endpoint for people's devices goes by. Its
	// certificate proves nothing: the endpoint is known by its key.
	serverName = "consumer-masque.cloudflareclient.com"
	tcpPort    = 443
	// udpPort is not 443 while there is a choice. Xray's Vision flow, which most VLESS
	// servers use, refuses UDP to port 443, and many servers block it to turn QUIC off.
	udpPort = 8443
	// http3Only is the one address known to take HTTP/3 and not HTTP/2; http2Address, next to
	// it, takes both. Registrations answer the second today, and answered the first before.
	http3Only, http2Address = "162.159.198.1", "162.159.198.2"
)

// resolvers look up names for connections that bring one. The queries travel inside the
// tunnel, and Cloudflare sees the connections anyway.
var resolvers = []string{"1.1.1.1", "1.0.0.1", "2606:4700:4700::1111", "2606:4700:4700::1001"}

// Transport is what carries the device's packets to Cloudflare.
type Transport int

const (
	HTTP3 Transport = iota // needs a server that carries UDP
	HTTP2                  // works through every server
)

func (t Transport) String() string {
	if t == HTTP2 {
		return "HTTP/2"
	}
	return "HTTP/3"
}

// Other is the transport to try when t doesn't work.
func (t Transport) Other() Transport {
	if t == HTTP2 {
		return HTTP3
	}
	return HTTP2
}

var (
	// ErrNoDevice means nothing is registered yet.
	ErrNoDevice = errors.New("no WARP device is registered")
	// ErrBadDevice means the saved device can't be used. Its message never quotes the file.
	ErrBadDevice = errors.New("the saved WARP device can't be read")
)

// Device is a registered WARP device.
type Device struct {
	ID          string    `json:"id"`
	Token       string    `json:"token"`
	PrivateKey  string    `json:"privateKey"`        // ECDSA P-256: PKCS #8 in base64
	EndpointKey string    `json:"endpointPublicKey"` // Cloudflare's: PKIX in base64
	Endpoint    string    `json:"endpoint"`          // always an IP, so nothing has to resolve a name
	Ports       []uint16  `json:"ports,omitempty"`   // the UDP ports the endpoint answers on
	Addresses   []string  `json:"addresses"`
	Registered  time.Time `json:"registeredAt"`
}

// String keeps the keys out of a log line that prints a device by mistake.
func (Device) String() string { return "WARP device" }

// GoString does the same for %#v.
func (d Device) GoString() string { return d.String() }

func (d Device) validate() error {
	if d.ID == "" || d.Token == "" {
		return errors.New("it has no identity")
	}
	key, err := base64.StdEncoding.DecodeString(d.PrivateKey)
	if err == nil && len(key) == 32 {
		// Builds from before MASQUE saved these. Cloudflare could turn such a device into one
		// of ours, but nothing changes a device unless the person asks for it.
		return errors.New("it is a WireGuard device, which Masir doesn't use any more")
	}
	if err != nil || !validPrivateKey(key) { // Xray decodes it as strictly
		return errors.New("its private key is not an ECDSA key")
	}
	if key, err := base64.StdEncoding.DecodeString(d.EndpointKey); err != nil || !validPublicKey(key) {
		return errors.New("its endpoint key is not a public key")
	}
	if ip, err := netip.ParseAddr(d.Endpoint); err != nil || ip.IsUnspecified() {
		return errors.New("its endpoint is not an IP address")
	}
	if len(d.Addresses) == 0 {
		return errors.New("it has no address")
	}
	for _, a := range d.Addresses {
		if _, err := netip.ParsePrefix(a); err != nil {
			return errors.New("its address is not a prefix")
		}
	}
	return nil
}

func validPrivateKey(der []byte) bool {
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	key, ok := parsed.(*ecdsa.PrivateKey)
	return err == nil && ok && key.Curve == elliptic.P256()
}

func validPublicKey(der []byte) bool {
	_, err := x509.ParsePKIXPublicKey(der)
	return err == nil
}

// address is where the device reaches Cloudflare over t.
func (d Device) address(t Transport) (ip string, port uint16) {
	if t == HTTP2 {
		if d.Endpoint == http3Only {
			return http2Address, tcpPort
		}
		return d.Endpoint, tcpPort
	}
	port = udpPort
	if len(d.Ports) > 0 && !slices.Contains(d.Ports, port) {
		for _, p := range d.Ports {
			if p != 0 {
				port = p
			}
			if p != 0 && p != 443 {
				break
			}
		}
	}
	return d.Endpoint, port
}

// Outbound is the device as an Xray outbound that reaches Cloudflare over t, through the
// outbound tagged dialer: the path is dialer, then WARP. The other way round would leave
// dialer's server as the exit.
//
// Xray picks HTTP/2 only when alpn names it alone, and never moves from one to the other.
func (d Device) Outbound(tag, dialer string, t Transport) (json.RawMessage, error) {
	if dialer == "" {
		return nil, errors.New("the exit hop has no server to go through")
	}
	if err := d.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadDevice, err)
	}
	alpn := "h3"
	if t == HTTP2 {
		alpn = "h2"
	}
	ip, port := d.address(t)
	type obj = map[string]any
	return json.Marshal(obj{
		"tag": tag, "protocol": "masque",
		"settings": obj{"address": ip, "port": port, "remoteDNS": resolvers},
		"streamSettings": obj{
			"network": "masque", "security": "tls",
			"tlsSettings": obj{"serverName": serverName, "alpn": []string{alpn}},
			"masqueSettings": obj{"warp": obj{
				"privateKey": d.PrivateKey, "publicKey": d.EndpointKey, "address": d.Addresses,
			}},
			"sockopt": obj{"dialerProxy": dialer},
		},
	})
}

// Load reads the device from the daemon's directory.
func Load(dir string) (Device, error) {
	raw, err := userfs.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, fs.ErrNotExist) {
		return Device{}, ErrNoDevice
	}
	if err != nil {
		return Device{}, fmt.Errorf("%w: %v", ErrBadDevice, err)
	}
	var d Device
	if json.Unmarshal(raw, &d) != nil {
		return Device{}, fmt.Errorf("%w: %s is damaged", ErrBadDevice, File)
	}
	if err := d.validate(); err != nil {
		return Device{}, fmt.Errorf("%w: %v", ErrBadDevice, err)
	}
	return d, nil
}

// Save writes the device, readable only by its owner.
func Save(dir string, d Device) error {
	if err := d.validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return userfs.Write(filepath.Join(dir, File), raw)
}
