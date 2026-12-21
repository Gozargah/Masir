package analytics

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var errBlocked = errors.New("analytics request was blocked by a captive portal")

// gateTransport is the opt-out boundary. SetEnabled(false) blocks it and cancels
// every request already inside RoundTrip before the SDK is closed, so Close's
// final drain cannot reach the network.
type gateTransport struct {
	next    http.RoundTripper
	mu      sync.Mutex
	blocked bool
	nextID  uint64
	cancels map[uint64]context.CancelFunc
}

func newGateTransport(next http.RoundTripper) *gateTransport {
	return &gateTransport{next: next, cancels: map[uint64]context.CancelFunc{}}
}

func (g *gateTransport) begin(ctx context.Context) (context.Context, func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocked {
		return nil, nil, false
	}
	reqCtx, cancel := context.WithCancel(ctx)
	id := g.nextID
	g.nextID++
	g.cancels[id] = cancel
	done := func() {
		cancel()
		g.mu.Lock()
		delete(g.cancels, id)
		g.mu.Unlock()
	}
	return reqCtx, done, true
}

func (g *gateTransport) block() {
	g.mu.Lock()
	g.blocked = true
	for _, cancel := range g.cancels {
		cancel()
	}
	clear(g.cancels)
	g.mu.Unlock()
}

func blockedResponse(req *http.Request) *http.Response {
	// A synthetic non-retryable response drops the SDK's drained queue immediately
	// without touching the network or waiting out a retry backoff.
	return &http.Response{
		StatusCode: 400,
		Status:     "400 Bad Request",
		Header:     http.Header{},
		Body:       http.NoBody,
		Request:    req,
	}
}

func (g *gateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, done, ok := g.begin(req.Context())
	if !ok {
		return blockedResponse(req), nil
	}
	defer done()
	r := req.Clone(ctx)
	resp, err := g.next.RoundTrip(r)
	if err != nil && g.isBlocked() {
		return blockedResponse(req), nil
	}
	return resp, err
}

func (g *gateTransport) isBlocked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blocked
}

// Proxy is the running Xray core. Analytics goes direct first, then through this when
// the direct route is blocked.
type Proxy interface {
	Running() bool
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// retryTransport sends a PostHog batch directly, then through the proxy when the direct
// attempt fails or a censorship block page comes back.
type retryTransport struct {
	direct *http.Transport
	proxy  *http.Transport
	core   Proxy
}

func newTransport(core Proxy, directDial func(ctx context.Context, network, addr string) (net.Conn, error)) http.RoundTripper {
	if directDial == nil {
		directDial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	t := &retryTransport{
		direct: &http.Transport{
			Proxy:                 nil,
			DialContext:           directDial,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 8 * time.Second,
			ForceAttemptHTTP2:     true,
		},
		core: core,
	}
	if core != nil {
		t.proxy = &http.Transport{
			Proxy:                 nil,
			DialContext:           core.Dial,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 8 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return t
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := readBody(req)
	if err != nil {
		return t.direct.RoundTrip(req)
	}
	resp, err := t.send(t.direct, req, body)
	if err == nil && !blocked(resp) {
		return resp, nil
	}
	if t.proxy == nil || t.core == nil || !t.core.Running() {
		if resp != nil {
			resp.Body.Close()
		}
		if err != nil {
			return nil, err
		}
		return nil, errBlocked
	}
	if resp != nil {
		resp.Body.Close()
	}
	return t.send(t.proxy, req, body)
}

func (t *retryTransport) send(tr *http.Transport, req *http.Request, body []byte) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return tr.RoundTrip(r)
}

func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	defer req.Body.Close()
	if req.GetBody != nil {
		rc, err := req.GetBody()
		if err == nil {
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 1<<20))
		}
	}
	return io.ReadAll(io.LimitReader(req.Body, 1<<20))
}

// blocked recognizes a firewall or captive-portal page. PostHog answers with JSON, so
// an HTML response (even a 2xx block page) should be retried through the proxy.
func blocked(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")
}
