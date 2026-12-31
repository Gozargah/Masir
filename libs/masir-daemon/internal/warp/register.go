package warp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

const (
	tunnelType = "masque"
	// Host is Cloudflare's registration service.
	Host = "api.cloudflareclient.com"
	// apiURL and clientVersion name one release of Cloudflare's Android client. The
	// service answers by version, so both stay as they are until a newer pair is tested.
	apiURL        = "https://" + Host + "/v0a4471"
	clientVersion = "a-6.35-4471"
	userAgent     = "okhttp/3.12.1"

	maxAnswer = 64 << 10
)

// Service registers and removes devices. Client decides the way there: masird gives it one
// that only dials through the selected server.
type Service struct {
	Client *http.Client
	URL    string // empty means Cloudflare's
}

// answer is the part of the registration's answer a device needs.
type answer struct {
	ID         string `json:"id"`
	Token      string `json:"token"`
	TunnelType string `json:"tunnel_type"`
	Config     struct {
		Peers []struct {
			PublicKey string `json:"public_key"` // PEM
			Endpoint  struct {
				V4    string   `json:"v4"`
				V6    string   `json:"v6"`
				Ports []uint16 `json:"ports"`
			} `json:"endpoint"`
		} `json:"peers"`
		Interface struct {
			Addresses struct {
				V4 string `json:"v4"`
				V6 string `json:"v6"`
			} `json:"addresses"`
		} `json:"interface"`
	} `json:"config"`
}

// Register creates a device. Only the public key and the fixed client description are
// sent: nothing about this machine or person.
//
// Cloudflare's own app registers a WireGuard key and changes it to a MASQUE one with a second
// request. One request that names the key's type does the same.
func (s Service) Register(ctx context.Context) (Device, error) {
	private, public, err := newKey()
	if err != nil {
		return Device{}, err
	}
	now := time.Now().UTC()
	body, err := json.Marshal(map[string]string{
		"key":         public,
		"key_type":    "secp256r1",
		"tunnel_type": tunnelType,
		"tos":         now.Format("2006-01-02T15:04:05.000Z"),
		"type":        "Android",
		"model":       "PC",
		"locale":      "en_US",
		"install_id":  "",
		"fcm_token":   "",
	})
	if err != nil {
		return Device{}, err
	}
	raw, err := s.do(ctx, http.MethodPost, "/reg", "", body)
	if err != nil {
		return Device{}, fmt.Errorf("register with WARP: %w", err)
	}
	d, err := parseAnswer(raw)
	if err != nil {
		return Device{}, fmt.Errorf("register with WARP: Cloudflare's answer isn't one Masir understands: %w", err)
	}
	d.PrivateKey = private
	d.Registered = now.Truncate(time.Second)
	if err := d.validate(); err != nil {
		return Device{}, fmt.Errorf("register with WARP: Cloudflare's answer isn't one Masir understands: %w", err)
	}
	return d, nil
}

// Delete removes the device from Cloudflare.
func (s Service) Delete(ctx context.Context, d Device) error {
	if _, err := s.do(ctx, http.MethodDelete, "/reg/"+url.PathEscape(d.ID), d.Token, nil); err != nil {
		return fmt.Errorf("remove the WARP device: %w", err)
	}
	return nil
}

// do returns errors without the URL or the answer: one names the device and the other can
// hold its token.
func (s Service) do(ctx context.Context, method, path, token string, body []byte) ([]byte, error) {
	base := s.URL
	if base == "" {
		base = apiURL
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("bad address")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("CF-Client-Version", clientVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		if u, ok := errors.AsType[*url.Error](err); ok {
			err = u.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("Cloudflare didn't answer through the server in time")
		}
		return nil, fmt.Errorf("no answer from Cloudflare through the server: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, errors.New("Cloudflare is refusing new devices from this server for now (too many requests)")
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, fmt.Errorf("Cloudflare refused with status %d", resp.StatusCode)
	case len(raw) > maxAnswer:
		return nil, errors.New("the answer is too large")
	}
	return raw, nil
}

func newKey() (private, public string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	secret, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	shown, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(secret), base64.StdEncoding.EncodeToString(shown), nil
}

func parseAnswer(raw []byte) (Device, error) {
	var a answer
	if json.Unmarshal(raw, &a) != nil {
		return Device{}, errors.New("not the expected JSON")
	}
	if a.TunnelType != tunnelType {
		return Device{}, errors.New("a device that doesn't speak MASQUE")
	}
	if len(a.Config.Peers) == 0 {
		return Device{}, errors.New("no peer")
	}
	peer := a.Config.Peers[0]
	key, _ := pem.Decode([]byte(peer.PublicKey))
	if key == nil {
		return Device{}, errors.New("no usable endpoint key")
	}
	d := Device{ID: a.ID, Token: a.Token, Ports: peer.Endpoint.Ports, EndpointKey: base64.StdEncoding.EncodeToString(key.Bytes)}
	// IPv4 first, as few servers have IPv6. The port with the address is always 0.
	for _, candidate := range []string{peer.Endpoint.V4, peer.Endpoint.V6} {
		if ip, ok := endpointIP(candidate); ok {
			d.Endpoint = ip.String()
			break
		}
	}
	if d.Endpoint == "" {
		return Device{}, errors.New("no usable endpoint")
	}
	for _, a := range []string{a.Config.Interface.Addresses.V4, a.Config.Interface.Addresses.V6} {
		if ip, err := netip.ParseAddr(a); err == nil {
			d.Addresses = append(d.Addresses, netip.PrefixFrom(ip, ip.BitLen()).String())
		}
	}
	return d, nil
}

func endpointIP(s string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr(), !ap.Addr().IsUnspecified()
	}
	ip, err := netip.ParseAddr(s)
	return ip, err == nil && !ip.IsUnspecified()
}
