// Package warp keeps the Cloudflare WARP device masird uses as an exit hop: how it is
// registered, where its keys are, and the Xray outbound it becomes.
//
// Cloudflare's registration service is not a published API. Everything it answered is
// saved, so a change there stops new registrations and not the devices that exist.
package warp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// File is the device's file in the daemon's directory. It holds keys, so it is not part
// of the settings, which clients read.
const File = "warp.json"

// mtu is what Cloudflare's own client uses. The packets travel inside the server's
// connection, which adds its own headers.
const mtu = 1280

var (
	// ErrNoDevice means nothing is registered yet.
	ErrNoDevice = errors.New("no WARP device is registered")
	// ErrBadDevice means the saved device can't be used. Its message never quotes the file.
	ErrBadDevice = errors.New("the saved WARP device can't be read")
)

// Device is a registered WARP device.
type Device struct {
	ID         string    `json:"id"`
	Token      string    `json:"token"`
	PrivateKey string    `json:"privateKey"` // base64, as the peer's key
	PeerKey    string    `json:"peerPublicKey"`
	Endpoint   string    `json:"endpoint"` // always IP:port, so nothing has to resolve a name
	Addresses  []string  `json:"addresses"`
	Reserved   []byte    `json:"reserved,omitempty"` // Cloudflare's client ID, 3 bytes
	Registered time.Time `json:"registeredAt"`
}

// String keeps the keys out of a log line that prints a device by mistake.
func (Device) String() string { return "WARP device" }

// GoString does the same for %#v.
func (d Device) GoString() string { return d.String() }

func (d Device) validate() error {
	if d.ID == "" || d.Token == "" {
		return errors.New("it has no identity")
	}
	for what, key := range map[string]string{"private key": d.PrivateKey, "peer key": d.PeerKey} {
		if !validKey(key) {
			return fmt.Errorf("its %s is not a WireGuard key", what)
		}
	}
	endpoint, err := netip.ParseAddrPort(d.Endpoint)
	if err != nil || endpoint.Port() == 0 || endpoint.Addr().IsUnspecified() {
		return errors.New("its endpoint is not an IP address and port")
	}
	if len(d.Addresses) == 0 {
		return errors.New("it has no address")
	}
	for _, a := range d.Addresses {
		if _, err := netip.ParsePrefix(a); err != nil {
			return errors.New("its address is not a prefix")
		}
	}
	if len(d.Reserved) != 0 && len(d.Reserved) != 3 {
		return errors.New("its client ID is not 3 bytes")
	}
	return nil
}

// Outbound is the device as an Xray outbound that reaches Cloudflare through the outbound
// tagged dialer: the path is dialer, then WARP. The other way round would leave dialer's
// server as the exit.
//
// noKernelTun is not optional. On Linux Xray otherwise creates an interface, routes and
// rules of its own, next to Masir's tunnel and outside what the service may do.
func (d Device) Outbound(tag, dialer string) (json.RawMessage, error) {
	if dialer == "" {
		return nil, errors.New("the exit hop has no server to go through")
	}
	if err := d.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadDevice, err)
	}
	reserved := make([]int, len(d.Reserved)) // []byte would marshal as a string
	for i, b := range d.Reserved {
		reserved[i] = int(b)
	}
	type obj = map[string]any
	return json.Marshal(obj{
		"tag": tag, "protocol": "wireguard",
		"settings": obj{
			"noKernelTun": true,
			"secretKey":   d.PrivateKey,
			"address":     d.Addresses,
			"mtu":         mtu,
			"reserved":    reserved,
			"peers": []obj{{
				"publicKey":  d.PeerKey,
				"endpoint":   d.Endpoint,
				"keepAlive":  25,
				"allowedIPs": []string{"0.0.0.0/0", "::/0"},
			}},
		},
		"streamSettings": obj{"sockopt": obj{"dialerProxy": dialer}},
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
