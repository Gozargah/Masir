package analytics

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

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

// Proxy reaches the network through the selected server, and only through it. Analytics
// never connects directly: that would show the network an analytics connection from the
// person's own address.
type Proxy interface {
	// Running reports whether a connection can be made now.
	Running() bool
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

var errNoProxy = errors.New("analytics needs a running proxy")

func newTransport(proxy Proxy) http.RoundTripper {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if proxy == nil {
				return nil, errNoProxy
			}
			return proxy.Dial(ctx, network, addr)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		// Short, so a reused connection doesn't outlive a server switch for long.
		IdleConnTimeout:   30 * time.Second,
		ForceAttemptHTTP2: true,
	}
}
