package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const (
	// localProxyWait bounds how long the path tried first may take to bring a response's
	// headers while the local proxy runs. MyGo gives a request and its redirects 30
	// seconds, so a dead server or a hung direct path leaves the other half of them.
	localProxyWait = 15 * time.Second
	// localProxyRest is how long requests start on the other path after it answered
	// what the local proxy couldn't: the redirects of one check must not each wait out
	// localProxyWait. It is short, because that path may be the one that is throttled.
	localProxyRest = 30 * time.Second
)

var errNoLocalProxy = errors.New("masir's local proxy isn't running")

// localProxy is the running proxy's address on this machine, or none. The main thread
// sets it from the daemon's statuses, and the updater's requests read it anywhere.
type localProxy struct{ addr atomic.Pointer[url.URL] }

// follow takes what a status says about the proxy; nil is a daemon that doesn't answer.
func (p *localProxy) follow(st *pb.Status) {
	next := localProxyURL(st)
	if last := p.addr.Load(); last != nil && next != nil && *last == *next {
		return // the same proxy keeps its identity, which updateTransport.rested compares
	}
	p.addr.Store(next)
}

// localProxyURL is the proxy a status reports, always on loopback: with Allow LAN it
// listens on 0.0.0.0. The port is the one that runs, since a saved one may have failed
// to apply. It speaks SOCKS5 and HTTP; HTTP's CONNECT leaves names for Masir to resolve.
func localProxyURL(st *pb.Status) *url.URL {
	if !st.GetProxyRunning() {
		return nil
	}
	port := uint64(st.GetSettings().GetProxyPort())
	if _, running, err := net.SplitHostPort(st.GetProxyAddress()); err == nil {
		if n, err := strconv.ParseUint(running, 10, 16); err == nil && n != 0 {
			port = n
		}
	}
	if port == 0 {
		return nil
	}
	return &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10))}
}

// updateTransport carries the requests of MyGo's updater through Masir's local proxy
// while it runs, and as MyGo would by itself otherwise. When one path brings no
// response, the request is tried once on the other: a status can be a moment behind a
// proxy that just stopped or started, and an update must still arrive when the active
// server is dead. Either path carries the same HTTPS request, and MyGo checks the
// redirects and the signature of what arrives, whichever brought it.
type updateTransport struct {
	proxy         *localProxy
	local, system *http.Transport
	wait          time.Duration
	rested        atomic.Pointer[proxyRest]
}

type proxyRest struct {
	addr  *url.URL
	until time.Time
}

// newUpdateTransport makes the transport from system, the one MyGo would use.
func newUpdateTransport(proxy *localProxy, system *http.Transport) *updateTransport {
	t := &updateTransport{proxy: proxy, local: system.Clone(), system: system.Clone(), wait: localProxyWait}
	t.local.Proxy = func(*http.Request) (*url.URL, error) {
		if addr := proxy.addr.Load(); addr != nil {
			return addr, nil
		}
		return nil, errNoLocalProxy // never direct from here: that is the system path's job
	}
	return t
}

func (t *updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || loopbackURL(req.URL.String()) {
		return t.system.RoundTrip(req) // a test's release server on this machine
	}
	addr := t.proxy.addr.Load()
	if addr == nil || t.resting(addr) {
		return t.systemFirst(req)
	}
	return t.localFirst(req, addr)
}

func (t *updateTransport) localFirst(req *http.Request, addr *url.URL) (*http.Response, error) {
	resp, err := within(t.local, req, t.wait)
	if req.Context().Err() != nil {
		return resp, err
	}
	if err != nil {
		other, otherErr := t.system.RoundTrip(req)
		if otherErr != nil {
			return nil, bothFailed(otherErr, err)
		}
		t.rest(addr)
		return other, nil
	}
	// GitHub limits its API by address, and a server's address is shared by many people.
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		other, err := within(t.system, req, t.wait)
		if err != nil {
			return resp, nil
		}
		if other.StatusCode >= http.StatusBadRequest {
			other.Body.Close()
			return resp, nil
		}
		resp.Body.Close()
		t.rest(addr)
		return other, nil
	}
	return resp, nil
}

func (t *updateTransport) systemFirst(req *http.Request) (*http.Response, error) {
	var resp *http.Response
	var err error
	if t.proxy.addr.Load() == nil {
		resp, err = t.system.RoundTrip(req) // no other path to leave time for
	} else {
		resp, err = within(t.system, req, t.wait)
	}
	if err == nil || req.Context().Err() != nil || t.proxy.addr.Load() == nil {
		return resp, err
	}
	resp, localErr := within(t.local, req, t.wait)
	if localErr != nil {
		return nil, bothFailed(err, localErr)
	}
	t.rested.Store(nil)
	return resp, nil
}

func (t *updateTransport) rest(addr *url.URL) {
	t.rested.Store(&proxyRest{addr, time.Now().Add(localProxyRest)})
}

// resting reports whether addr failed a moment ago. A proxy that stopped and came back
// is a new one, even on the same port.
func (t *updateTransport) resting(addr *url.URL) bool {
	r := t.rested.Load()
	return r != nil && r.addr == addr && time.Now().Before(r.until)
}

func bothFailed(system, local error) error {
	return fmt.Errorf("%w (through Masir's proxy: %w)", system, local)
}

// within is one try that gives up when no response has started after d. The body has no
// deadline here: MyGo ends one that stalls, and cancels the request when it closes.
func within(rt http.RoundTripper, req *http.Request, d time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	late := time.AfterFunc(d, cancel)
	resp, err := rt.RoundTrip(req.WithContext(ctx))
	if late.Stop() || req.Context().Err() != nil {
		return resp, err
	}
	if err == nil {
		resp.Body.Close()
	}
	return nil, fmt.Errorf("no response within %v", d)
}
