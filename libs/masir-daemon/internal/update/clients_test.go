package update

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// counted makes a client that counts its requests and fails them with err when set.
type counted struct {
	n   int
	err error
}

func (c *counted) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		c.n++
		if c.err != nil {
			return nil, c.err
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

func fileServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "data") }))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The proxy is the path the person chose, and often the only one that reaches GitHub:
// a running proxy carries the request, and the direct path isn't asked.
func TestARunningProxyCarriesTheRequest(t *testing.T) {
	url := fileServer(t)
	var proxy, direct counted
	c := Clients{Direct: direct.client(), Proxy: proxy.client(), Rest: &Rest{}}
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if proxy.n != 1 || direct.n != 0 {
		t.Errorf("proxy %d, direct %d requests, want 1 and 0", proxy.n, direct.n)
	}
	if c.Rest.Resting() {
		t.Error("a proxy that answered rests")
	}
}

func TestWithoutAProxyTheRequestGoesDirectly(t *testing.T) {
	url := fileServer(t)
	var direct counted
	if _, err := fetchSmall(context.Background(), Clients{Direct: direct.client()}, url); err != nil {
		t.Fatal(err)
	}
	if direct.n != 1 {
		t.Errorf("direct %d requests, want 1", direct.n)
	}
}

func TestDownloadFallsBackToTheDirectPath(t *testing.T) {
	url := fileServer(t)
	proxy := counted{err: errors.New("dead server")}
	path := filepath.Join(t.TempDir(), "f")
	c := Clients{Direct: http.DefaultClient, Proxy: proxy.client()}
	if err := download(context.Background(), c, url, path, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "data" {
		t.Errorf("got %q", got)
	}
	if proxy.n != 1 {
		t.Errorf("proxy %d requests, want 1", proxy.n)
	}
}

// An update asks for a release, a checksum list, a signature and an archive. A proxy
// whose server is dead must cost the wait once, not once for each of them.
func TestAProxyThatFailedRests(t *testing.T) {
	url := fileServer(t)
	proxy := counted{err: errors.New("dead server")}
	var direct counted
	c := Clients{Direct: direct.client(), Proxy: proxy.client(), Rest: &Rest{}}
	for range 3 {
		if _, err := fetchSmall(context.Background(), c, url); err != nil {
			t.Fatal(err)
		}
	}
	if proxy.n != 1 || direct.n != 3 {
		t.Fatalf("proxy %d, direct %d requests, want 1 and 3", proxy.n, direct.n)
	}

	c.Rest.until = time.Now().Add(-time.Second) // the rest is over
	proxy.err = nil
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if proxy.n != 2 || direct.n != 3 {
		t.Errorf("after the rest: proxy %d, direct %d requests, want 2 and 3", proxy.n, direct.n)
	}
}

// A resting proxy is still the backup: the direct path may be the filtered one.
func TestARestingProxyIsStillTheBackup(t *testing.T) {
	url := fileServer(t)
	var proxy counted
	direct := counted{err: errors.New("filtered")}
	c := Clients{Direct: direct.client(), Proxy: proxy.client(), Rest: &Rest{}}
	c.Rest.Start()
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if direct.n != 1 || proxy.n != 1 {
		t.Errorf("direct %d, proxy %d requests, want 1 and 1", direct.n, proxy.n)
	}
	if c.Rest.Resting() {
		t.Error("the proxy still rests after it answered where the direct path didn't")
	}
}

// GitHub limits its API by address, and many people share a server's: a refusal through
// the proxy is asked for once more on the direct path.
func TestAStatusThroughTheProxyIsAskedForDirectly(t *testing.T) {
	url := fileServer(t)
	var direct counted
	limited := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Status: "403 Forbidden", Body: http.NoBody, Request: r}, nil
	})}
	c := Clients{Direct: direct.client(), Proxy: limited}
	body, err := fetchSmall(context.Background(), c, url)
	if err != nil || string(body) != "data" {
		t.Fatalf("body %q, err %v", body, err)
	}
	if direct.n != 1 {
		t.Errorf("direct %d requests, want 1", direct.n)
	}
}

func TestAFailureOnBothPathsNamesBoth(t *testing.T) {
	proxy := counted{err: errors.New("dead server")}
	direct := counted{err: errors.New("filtered")}
	c := Clients{Direct: direct.client(), Proxy: proxy.client(), Rest: &Rest{}}
	_, err := fetchSmall(context.Background(), c, "https://example.invalid/checksums.txt")
	if err == nil || !strings.Contains(err.Error(), "dead server") || !strings.Contains(err.Error(), "(directly: ") || !strings.Contains(err.Error(), "filtered") {
		t.Fatalf("err = %v, want the proxy's failure and then the direct one", err)
	}
	if c.Rest.Resting() {
		t.Error("the proxy rests though the direct path didn't answer either")
	}
}

// A cancelled request isn't a failed path: nothing is asked for again.
func TestACancelledRequestIsNotTriedAgain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var direct counted
	cancelling := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, context.Canceled
	})}
	c := Clients{Direct: direct.client(), Proxy: cancelling, Rest: &Rest{}}
	if _, err := fetchSmall(ctx, c, "https://example.invalid/checksums.txt"); err == nil {
		t.Fatal("no error")
	}
	if direct.n != 0 || c.Rest.Resting() {
		t.Errorf("direct %d requests, resting %v, want 0 and false", direct.n, c.Rest.Resting())
	}
}

// The person selects another server while a request that failed on the old one is still
// getting its answer directly. That answer is about the old server: the new one goes first.
func TestAFailureOfAReplacedProxyStartsNoRest(t *testing.T) {
	url := fileServer(t)
	rest := &Rest{}
	proxy := counted{err: errors.New("dead server")}
	direct := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rest.End() // another server is selected meanwhile
		return http.DefaultTransport.RoundTrip(r)
	})}
	c := Clients{Direct: direct, Proxy: proxy.client(), Rest: rest}
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if rest.Resting() {
		t.Fatal("the new proxy rests for what the one before it failed")
	}

	// The same proxy still rests when nothing replaced it.
	c.Direct = http.DefaultClient
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if !rest.Resting() {
		t.Fatal("a proxy that failed where the direct path answered doesn't rest")
	}
}

// The other way round: a request that began while the old proxy rested gets its answer
// through that old proxy after a new one has failed and rests. The new one keeps resting.
func TestAnAnswerOfAReplacedProxyEndsNoRest(t *testing.T) {
	url := fileServer(t)
	rest := &Rest{}
	rest.Start()
	direct := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		rest.End()   // another server is selected meanwhile,
		rest.Start() // and it fails where the direct path answers
		return nil, errors.New("filtered")
	})}
	var proxy counted
	c := Clients{Direct: direct, Proxy: proxy.client(), Rest: rest}
	if _, err := fetchSmall(context.Background(), c, url); err != nil {
		t.Fatal(err)
	}
	if !rest.Resting() {
		t.Fatal("an answer through the proxy before ended the rest of the one that runs now")
	}
}
