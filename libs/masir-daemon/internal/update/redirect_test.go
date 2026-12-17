package update

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type redirectTransport struct {
	mu      sync.Mutex
	schemes []string
	from    string
	to      string
}

func (r *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.schemes = append(r.schemes, req.URL.Scheme)
	r.mu.Unlock()
	header := make(http.Header)
	if req.URL.Scheme+"://"+req.URL.Host == r.from {
		header.Set("Location", r.to)
		return &http.Response{StatusCode: http.StatusFound, Status: "302 Found", Header: header, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	header.Set("Content-Type", "text/plain")
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: header, Body: io.NopCloser(strings.NewReader("data")), Request: req}, nil
}

func TestUpdateDownloadsRejectHTTPSRedirectDowngrade(t *testing.T) {
	for _, path := range []string{"download", "fetchSmall"} {
		t.Run(path, func(t *testing.T) {
			rt := &redirectTransport{from: "https://updates.example.test", to: "http://insecure.example.test/payload"}
			c := Clients{Direct: &http.Client{Transport: rt}}
			file := filepath.Join(t.TempDir(), "payload")
			var err error
			var body []byte
			if path == "download" {
				err = download(context.Background(), c, "https://updates.example.test/a", file, func(int64) {})
				body, _ = os.ReadFile(file)
			} else {
				body, err = fetchSmall(context.Background(), c, "https://updates.example.test/sums")
			}
			if err == nil {
				t.Fatal("download followed a cleartext redirect")
			}
			if len(rt.schemes) != 1 || rt.schemes[0] != "https" {
				t.Fatalf("request schemes = %v, want only the initial https hop", rt.schemes)
			}
			if string(body) == "data" {
				t.Fatal("cleartext response body was accepted")
			}
		})
	}
}

func TestHTTPSRedirectToHTTPSIsAllowed(t *testing.T) {
	rt := &redirectTransport{from: "https://updates.example.test", to: "https://cdn.example.test/payload"}
	c := Clients{Direct: &http.Client{Transport: rt}}
	body, err := fetchSmall(context.Background(), c, "https://updates.example.test/sums")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "data" {
		t.Fatalf("body = %q", body)
	}
	if len(rt.schemes) != 2 || rt.schemes[0] != "https" || rt.schemes[1] != "https" {
		t.Fatalf("schemes = %v", rt.schemes)
	}
}

func TestSecureRedirectPolicyChecksEveryHop(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://example.test/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSecureRedirect(req, nil); err == nil {
		t.Fatal("plain HTTP redirect was allowed")
	}
	req, _ = http.NewRequest(http.MethodGet, "http://127.0.0.1:1234/x", nil)
	if err := CheckSecureRedirect(req, nil); err != nil {
		t.Fatalf("loopback HTTP redirect = %v", err)
	}
	// A custom redirect policy is still consulted after the scheme check.
	client := SecureHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}})
	if client.CheckRedirect == nil {
		t.Fatal("SecureHTTPClient returned a client without redirect policy")
	}
}

func TestFetchDesktopPackageRejectsRedirectDowngrade(t *testing.T) {
	rt := &redirectTransport{from: "https://updates.example.test", to: "http://insecure.example.test/list"}
	r := PackageRequest{
		Base: "https://updates.example.test", Version: "0.1.7", Format: "deb", Arch: "amd64",
		Dir: t.TempDir(), Clients: Clients{Direct: &http.Client{Transport: rt}},
	}
	_, err := FetchDesktopPackage(context.Background(), r, func(int64, int64) {})
	if err == nil {
		t.Fatal("desktop package fetch followed a cleartext redirect")
	}
	if len(rt.schemes) != 1 || rt.schemes[0] != "https" {
		t.Fatalf("request schemes = %v, want only the initial https hop", rt.schemes)
	}
}
