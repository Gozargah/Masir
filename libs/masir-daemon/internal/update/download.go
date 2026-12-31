package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Clients reach the internet through the running proxy first and directly when that
// fails, as the app's own updater does: GitHub is often filtered where masir is used,
// and the proxy is the path the person chose. With no proxy they go directly.
type Clients struct {
	Direct    *http.Client
	Proxy     *http.Client // nil when no proxy runs
	UserAgent string
	// Rest remembers a proxy that failed where the direct path answered, so the requests
	// of one update don't each wait for it. Nil never rests.
	Rest *Rest
}

// proxyRest is how long requests start on the direct path after the proxy failed and
// the direct path answered.
const proxyRest = 30 * time.Second

// Rest is shared by the Clients of one proxy. The zero value is ready.
type Rest struct {
	mu    sync.Mutex
	until time.Time
	proxy uint64 // counts the proxies there have been; see End
}

// Resting reports whether requests start on the direct path now.
func (r *Rest) Resting() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.until)
}

// Start begins the rest: the proxy failed where the direct path answered.
func (r *Rest) Start() {
	if r != nil {
		r.startFor(r.current())
	}
}

// current names the proxy that a request is about to try.
func (r *Rest) current() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.proxy
}

// startFor is Start for a request that tried the proxy named. When that proxy has been
// replaced since, its failure says nothing about the one that runs now.
func (r *Rest) startFor(proxy uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if proxy == r.proxy {
		r.until = time.Now().Add(proxyRest)
	}
}

// End puts the proxy first again. Its owner calls it when the proxy is another one than the
// one that failed: a new server, or Xray started again. A request still on its way through
// the old one can't start the rest again.
func (r *Rest) End() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.until = time.Time{}
	r.proxy++
}

// answeredFor ends the rest because the proxy named answered where the direct path didn't.
// When it has been replaced since, that says nothing about the one that rests now.
func (r *Rest) answeredFor(proxy uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if proxy == r.proxy {
		r.until = time.Time{}
	}
}

func (c Clients) userAgent() string {
	if c.UserAgent == "" {
		return "masir"
	}
	return c.UserAgent
}

// do runs fn through the proxy, then directly if that failed and ctx is still live.
// While the proxy rests the order is the other way round. An HTTP status that isn't
// success counts as a failure too: GitHub limits its API by address, and many people
// share a server's.
func (c Clients) do(ctx context.Context, fn func(*http.Client) error) error {
	if c.Proxy == nil {
		return fn(SecureHTTPClient(c.Direct))
	}
	proxy := c.Rest.current()
	first, second, other := c.Proxy, c.Direct, "directly"
	if c.Rest.Resting() {
		first, second, other = c.Direct, c.Proxy, "through the proxy"
	}
	err := fn(SecureHTTPClient(first))
	if err == nil || ctx.Err() != nil {
		return err
	}
	if serr := fn(SecureHTTPClient(second)); serr != nil {
		return fmt.Errorf("%w (%s: %w)", err, other, serr)
	}
	if second == c.Direct {
		c.Rest.startFor(proxy)
	} else {
		c.Rest.answeredFor(proxy)
	}
	return nil
}

// CheckSecureRedirect enforces the HTTPS update policy on every redirect hop. Tests on
// loopback may still use plain HTTP through secureURL's exception.
func CheckSecureRedirect(req *http.Request, via []*http.Request) error {
	if err := secureURL(req.URL.String()); err != nil {
		return err
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// SecureHTTPClient returns a shallow copy of c whose redirect policy rejects any hop to
// a non-HTTPS URL. The original client and its transport are left untouched.
func SecureHTTPClient(c *http.Client) *http.Client {
	if c == nil {
		return nil
	}
	clone := *c
	previous := c.CheckRedirect
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := CheckSecureRedirect(req, via); err != nil {
			return err
		}
		if previous != nil {
			return previous(req, via)
		}
		return nil
	}
	return &clone
}

// secureURL keeps updates on HTTPS. A test server on the loopback interface is the only
// plain-HTTP exception; a release URL must never arrive over a cleartext network.
func secureURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		if host == "localhost" {
			return nil
		}
	}
	return fmt.Errorf("refusing %s: updates need HTTPS", raw)
}

// statusError is an HTTP status that isn't success: the server answered.
type statusError struct{ name, status string }

func (e *statusError) Error() string { return e.name + ": " + e.status }

// download fetches url into path. A partial file already at path is continued with a
// Range request, which is how a paused job resumes, including after switching from the
// proxy to the direct client. progress gets the bytes written each time.
func download(ctx context.Context, c Clients, url, path string, progress func(n int64)) error {
	return downloadSized(ctx, c, url, path, progress, nil)
}

// downloadSized is download that also reports the whole file's size once a response
// says it: from Content-Length on a 200, from Content-Range on a 206.
func downloadSized(ctx context.Context, c Clients, url, path string, progress func(n int64), size func(total int64)) error {
	if err := secureURL(url); err != nil {
		return err
	}
	return c.do(ctx, func(hc *http.Client) error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		have, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.userAgent())
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusPartialContent:
			if size != nil {
				if _, total, ok := strings.Cut(resp.Header.Get("Content-Range"), "/"); ok {
					if n, err := strconv.ParseInt(total, 10, 64); err == nil {
						size(n)
					}
				}
			}
		case http.StatusOK: // no resume support, or nothing to resume: start over
			if size != nil && resp.ContentLength >= 0 {
				size(resp.ContentLength)
			}
			if have > 0 {
				progress(-have)
			}
			if err := f.Truncate(0); err != nil {
				return err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		case http.StatusRequestedRangeNotSatisfiable:
			return nil // already complete; the checksum decides
		default:
			return &statusError{lastPart(url), resp.Status}
		}
		pr := &progressReader{r: resp.Body, progress: progress}
		_, err = io.Copy(f, pr)
		pr.flush()
		return err
	})
}

type progressReader struct {
	r        io.Reader
	progress func(int64)
	pending  int64
	lastEmit time.Time
}

const (
	progressFlushBytes    = 256 << 10
	progressFlushInterval = 50 * time.Millisecond
)

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.pending += int64(n)
		now := time.Now()
		if p.pending >= progressFlushBytes || p.lastEmit.IsZero() || now.Sub(p.lastEmit) >= progressFlushInterval {
			p.progress(p.pending)
			p.pending = 0
			p.lastEmit = now
		}
	}
	if err != nil {
		p.flush()
	}
	return n, err
}

func (p *progressReader) flush() {
	if p.pending > 0 {
		p.progress(p.pending)
		p.pending = 0
	}
}

// fetchSmall reads a small file, such as a checksum list, into memory.
func fetchSmall(ctx context.Context, c Clients, url string) ([]byte, error) {
	if err := secureURL(url); err != nil {
		return nil, err
	}
	var body []byte
	err := c.do(ctx, func(hc *http.Client) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.userAgent())
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return &statusError{lastPart(url), resp.Status}
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return err
	})
	return body, err
}

// checksum finds name's SHA-256 in a sha256sum-style list ("<hex>  name" per line;
// a single-file list may have just the hash).
func checksum(list []byte, name string) (string, error) {
	lines := strings.Split(strings.TrimSpace(string(list)), "\n")
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		file := ""
		if len(fields) > 1 {
			file = strings.TrimPrefix(fields[len(fields)-1], "*")
		}
		if file == name || (file == "" && len(lines) == 1) {
			if len(fields[0]) != sha256.Size*2 {
				break
			}
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum for %s", name)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verify(path, want string) error {
	got, err := fileSHA256(path)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New(lastPart(path) + " doesn't match its checksum; it was corrupted or tampered with in transit")
	}
	return nil
}

func lastPart(s string) string {
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		return s[i+1:]
	}
	return s
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
