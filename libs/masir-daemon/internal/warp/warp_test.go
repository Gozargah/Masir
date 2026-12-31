package warp

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Keys made for these tests; nothing knows them.
var testPrivateKey, testPublicKey = func() (string, string) {
	private, public, err := newKey()
	if err != nil {
		panic(err)
	}
	return private, public
}()

func testDevice() Device {
	return Device{ID: "device-id", Token: "secret-token", PrivateKey: testPrivateKey, EndpointKey: testPublicKey,
		Endpoint: "192.0.2.1", Ports: []uint16{443, 8443}, Addresses: []string{"172.16.0.2/32", "2001:db8::2/128"},
		Registered: time.Unix(1_700_000_000, 0).UTC()}
}

// goodAnswer has the shape of Cloudflare's: the key is PEM, and the addresses have port 0.
func goodAnswer() string {
	der, _ := base64.StdEncoding.DecodeString(testPublicKey)
	key, _ := json.Marshal(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	return fmt.Sprintf(`{"id":"device-id","token":"secret-token","key_type":"secp256r1","tunnel_type":"masque","config":{"client_id":"AQID",
		"peers":[{"public_key":%s,"endpoint":{"v4":"192.0.2.1:0","v6":"[2001:db8::1]:0","host":"engage.example.com:2408","ports":[443,500,8443]}}],
		"interface":{"addresses":{"v4":"172.16.0.2","v6":"2001:db8::2"}}}}`, key)
}

func TestSavedDevice(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("without a file: %v", err)
	}
	want := testDevice()
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || fmt.Sprint(got.fields()) != fmt.Sprint(want.fields()) {
		t.Fatalf("read back %v, %v", got.fields(), err)
	}
	info, err := os.Stat(filepath.Join(dir, File))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(verb, want); strings.Contains(s, want.PrivateKey) || strings.Contains(s, want.Token) {
			t.Errorf("%s prints the keys", verb)
		}
	}
}

// fields is everything a device holds, which printing one hides.
func (d Device) fields() []any {
	return []any{d.ID, d.Token, d.PrivateKey, d.EndpointKey, d.Endpoint, d.Ports, d.Addresses, d.Registered}
}

func TestDamagedDevice(t *testing.T) {
	change := func(f func(*Device)) string {
		d := testDevice()
		f(&d)
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for name, content := range map[string]string{
		"empty":        "",
		"cut short":    `{"id":"device-id","token":"secret-tok`,
		"no identity":  change(func(d *Device) { d.Token = "" }),
		"bad key":      change(func(d *Device) { d.PrivateKey = "secret-key" }),
		"key and junk": change(func(d *Device) { d.PrivateKey += "!" }),
		"bad endpoint": change(func(d *Device) { d.EndpointKey = d.PrivateKey }),
		"a name":       change(func(d *Device) { d.Endpoint = "engage.example.com" }),
		"no address":   change(func(d *Device) { d.Addresses = nil }),
		"another type": `["secret"]`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, File), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(dir)
			if !errors.Is(err, ErrBadDevice) {
				t.Fatalf("got %v", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("the error quotes the file: %v", err)
			}
		})
	}
}

// A file from a build that used WireGuard is a device that can't be used, and says so.
func TestWireGuardDevice(t *testing.T) {
	dir := t.TempDir()
	key := strings.Repeat("A", 43) + "="
	old := fmt.Sprintf(`{"id":"device-id","token":"secret-token","privateKey":%q,"peerPublicKey":%q,"endpoint":"192.0.2.1:2408",
		"addresses":["172.16.0.2/32"],"reserved":"AQID","registeredAt":"2026-12-28T00:00:00Z"}`, key, key)
	if err := os.WriteFile(filepath.Join(dir, File), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, ErrBadDevice) || !strings.Contains(err.Error(), "WireGuard") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("got %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, File)); err != nil || string(raw) != old {
		t.Fatalf("reading it changed it: %v", err)
	}
}

func TestRegister(t *testing.T) {
	var sent map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/reg" || r.Header.Get("CF-Client-Version") == "" {
			t.Errorf("got %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		_, _ = io.WriteString(w, goodAnswer())
	}))
	defer srv.Close()
	d, err := Service{Client: srv.Client(), URL: srv.URL}.Register(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "device-id" || d.Token != "secret-token" || d.EndpointKey != testPublicKey || d.Endpoint != "192.0.2.1" ||
		fmt.Sprint(d.Addresses) != "[172.16.0.2/32 2001:db8::2/128]" || fmt.Sprint(d.Ports) != "[443 500 8443]" {
		t.Fatalf("device %v", d.fields())
	}
	// One request: it names the kind of key and tunnel, and holds the public key alone.
	der, _ := base64.StdEncoding.DecodeString(d.PrivateKey)
	private, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	public, _ := x509.MarshalPKIXPublicKey(&private.(*ecdsa.PrivateKey).PublicKey)
	if sent["key"] != base64.StdEncoding.EncodeToString(public) || sent["key_type"] != "secp256r1" || sent["tunnel_type"] != "masque" {
		t.Fatalf("sent %v", sent)
	}
	if sent["model"] != "PC" || sent["install_id"] != "" {
		t.Fatalf("the request describes the machine: %v", sent)
	}
}

func TestRegisterFailures(t *testing.T) {
	answer := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"refused":     {answer(403, `{"token":"secret-token"}`), "status 403"},
		"too many":    {answer(429, ""), "too many requests"},
		"not JSON":    {answer(200, "<html>secret-token"), "understands"},
		"no peer":     {answer(200, `{"id":"a","token":"secret-token","config":{}}`), "understands"},
		"no token":    {answer(200, strings.Replace(goodAnswer(), `"secret-token"`, `""`, 1)), "understands"},
		"no endpoint": {answer(200, strings.NewReplacer("192.0.2.1:0", "", "[2001:db8::1]:0", "").Replace(goodAnswer())), "understands"},
		"WireGuard":   {answer(200, strings.Replace(goodAnswer(), `"masque"`, `"wireguard"`, 1)), "understands"},
		"bad key":     {answer(200, strings.Replace(goodAnswer(), "BEGIN PUBLIC KEY", "BEGIN", 1)), "understands"},
		"bad port":    {answer(200, strings.Replace(goodAnswer(), "8443", "70000", 1)), "understands"},
		"too large":   {answer(200, strings.Repeat(" ", maxAnswer+10)), "too large"},
		"silence": {func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body) // only then does the server notice that the caller left
			<-r.Context().Done()
		}, "in time"},
		"cut off": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "no answer from Cloudflare"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := Service{Client: srv.Client(), URL: srv.URL}.Register(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), srv.URL) {
				t.Fatalf("the error says too much: %v", err)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/reg/device-id" || r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	s := Service{Client: srv.Client(), URL: srv.URL}
	if err := s.Delete(context.Background(), testDevice()); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), Device{ID: "other"}); err == nil {
		t.Fatal("a refusal passed for a removal")
	}
}

type masque struct {
	Tag, Protocol string
	Settings      struct {
		Address   string
		Port      int
		RemoteDNS []string
	}
	StreamSettings struct {
		Network, Security string
		TLSSettings       struct{ ALPN []string }
		MASQUESettings    struct {
			Warp struct{ PrivateKey, PublicKey string }
		}
		Sockopt struct{ DialerProxy string }
	}
}

func outbound(t *testing.T, d Device, over Transport) (o masque) {
	t.Helper()
	raw, err := d.Outbound("exit", "server", over)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOutbound(t *testing.T) {
	d := testDevice()
	for over, want := range map[Transport]struct {
		alpn string
		port int
	}{HTTP3: {"h3", 8443}, HTTP2: {"h2", 443}} {
		o := outbound(t, d, over)
		s := o.StreamSettings
		if o.Tag != "exit" || o.Protocol != "masque" || s.Network != "masque" || s.Security != "tls" || s.Sockopt.DialerProxy != "server" {
			t.Errorf("%v: outbound %+v", over, o)
		}
		if fmt.Sprint(s.TLSSettings.ALPN) != "["+want.alpn+"]" || o.Settings.Port != want.port || o.Settings.Address != d.Endpoint {
			t.Errorf("%v: goes to %s:%d with %v", over, o.Settings.Address, o.Settings.Port, s.TLSSettings.ALPN)
		}
		if s.MASQUESettings.Warp.PrivateKey != d.PrivateKey || s.MASQUESettings.Warp.PublicKey != d.EndpointKey {
			t.Errorf("%v: not the device's keys", over)
		}
		if len(o.Settings.RemoteDNS) == 0 {
			t.Errorf("%v: who resolves names is left to Xray", over)
		}
	}
	if _, err := d.Outbound("exit", "", HTTP3); err == nil {
		t.Fatal("a hop with no server to go through would dial directly")
	}
}

func TestEndpointAddress(t *testing.T) {
	for _, tc := range []struct {
		ports []uint16
		want  int
	}{
		{nil, 8443}, {[]uint16{443, 500, 8443}, 8443}, {[]uint16{443, 0, 500, 1701}, 500}, {[]uint16{443}, 443}, {[]uint16{0}, 8443},
	} {
		d := testDevice()
		d.Ports = tc.ports
		if got := outbound(t, d, HTTP3).Settings.Port; got != tc.want {
			t.Errorf("with ports %v HTTP/3 uses %d, want %d", tc.ports, got, tc.want)
		}
	}
	// The older endpoint takes no HTTP/2.
	d := testDevice()
	d.Endpoint = http3Only
	if got := outbound(t, d, HTTP3).Settings.Address; got != http3Only {
		t.Errorf("HTTP/3 goes to %s", got)
	}
	if got := outbound(t, d, HTTP2).Settings.Address; got != http2Address {
		t.Errorf("HTTP/2 goes to %s", got)
	}
}
