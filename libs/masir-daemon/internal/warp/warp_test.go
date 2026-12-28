package warp

import (
	"context"
	"encoding/json"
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

var testKey = strings.Repeat("A", 43) + "="

func testDevice() Device {
	return Device{ID: "device-id", Token: "secret-token", PrivateKey: strings.Repeat("B", 42) + "A=", PeerKey: testKey,
		Endpoint: "192.0.2.1:2408", Addresses: []string{"172.16.0.2/32", "2001:db8::2/128"}, Reserved: []byte{1, 2, 3},
		Registered: time.Unix(1_700_000_000, 0).UTC()}
}

func goodAnswer() string {
	return fmt.Sprintf(`{"id":"device-id","token":"secret-token","config":{"client_id":"AQID",
		"peers":[{"public_key":%q,"endpoint":{"v4":"192.0.2.1:0","v6":"[2001:db8::1]:0","host":"engage.example.com:2408"}}],
		"interface":{"addresses":{"v4":"172.16.0.2","v6":"2001:db8::2"}}}}`, testKey)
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
	return []any{d.ID, d.Token, d.PrivateKey, d.PeerKey, d.Endpoint, d.Addresses, d.Reserved, d.Registered}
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
		"a name":       change(func(d *Device) { d.Endpoint = "engage.example.com:2408" }),
		"no address":   change(func(d *Device) { d.Addresses = nil }),
		"bad reserved": change(func(d *Device) { d.Reserved = []byte{1} }),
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
	if d.ID != "device-id" || d.Token != "secret-token" || d.PeerKey != testKey || d.Endpoint != "192.0.2.1:2408" ||
		fmt.Sprint(d.Addresses) != "[172.16.0.2/32 2001:db8::2/128]" || fmt.Sprint(d.Reserved) != "[1 2 3]" {
		t.Fatalf("device %v", d.fields())
	}
	if !validKey(d.PrivateKey) || sent["key"] == d.PrivateKey || !validKey(sent["key"]) {
		t.Fatal("the request has to carry the public key and only that")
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

func TestOutbound(t *testing.T) {
	raw, err := testDevice().Outbound("exit", "server")
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Tag, Protocol  string
		Settings       struct{ NoKernelTun bool }
		StreamSettings struct{ Sockopt struct{ DialerProxy string } }
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	if o.Tag != "exit" || o.Protocol != "wireguard" || !o.Settings.NoKernelTun || o.StreamSettings.Sockopt.DialerProxy != "server" {
		t.Fatalf("outbound: %+v", o)
	}
	if _, err := testDevice().Outbound("exit", ""); err == nil {
		t.Fatal("a hop with no server to go through would dial directly")
	}
}
