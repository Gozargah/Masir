package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// giveUp is when a test calls a wait endless.
const giveUp = 5 * time.Second

func inTime[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(giveUp):
		t.Fatalf("still waiting for %s", what)
		panic("unreachable")
	}
}

type checkAnswer struct {
	rel *pb.ReleaseInfo
	err error
}

func check(ctx context.Context, s *Server) <-chan checkAnswer {
	ch := make(chan checkAnswer, 1)
	go func() {
		res, err := s.CheckUpdate(ctx, &pb.CheckUpdateRequest{Force: true})
		ch <- checkAnswer{res.GetRelease(), err}
	}()
	return ch
}

// heldRelease makes GitHub hold every check until answer is closed. With deaf it doesn't
// notice that the check was given up, as a wait for a lock wouldn't.
func heldRelease(t *testing.T, limit time.Duration, deaf bool) (asked *atomic.Int32, began chan struct{}, answer chan struct{}) {
	t.Helper()
	asked, began, answer = &atomic.Int32{}, make(chan struct{}, 10), make(chan struct{})
	oldAsk, oldLimit := latestRelease, releaseCheckLimit
	releaseCheckLimit = limit
	latestRelease = func(ctx context.Context, _ update.Clients, _, _ string, _ bool) (*update.Release, string, bool, error) {
		asked.Add(1)
		began <- struct{}{}
		done := ctx.Done()
		if deaf {
			done = nil
		}
		select {
		case <-answer:
			return &update.Release{Tag: "v9.9.9", Published: time.Now()}, "v9.9.9", false, nil
		case <-done:
			return nil, "", false, fmt.Errorf("get the release: %w", ctx.Err())
		}
	}
	t.Cleanup(func() { latestRelease, releaseCheckLimit = oldAsk, oldLimit })
	return asked, began, answer
}

func TestAnUpdateCheckEndsAtItsLimit(t *testing.T) {
	for _, deaf := range []bool{false, true} {
		t.Run(fmt.Sprintf("deaf %v", deaf), func(t *testing.T) {
			s := newTestServer(t)
			s.upd = &updates{}
			_, began, answer := heldRelease(t, 100*time.Millisecond, deaf)
			defer close(answer)
			first := check(context.Background(), s)
			inTime(t, "the check to begin", began)
			second := check(context.Background(), s) // the person clicks while it runs
			for _, ch := range []<-chan checkAnswer{first, second} {
				err := inTime(t, "the check to end", ch).err
				if status.Code(err) != codes.Unknown || status.Convert(err).Message() != failure.CheckTimedOut {
					t.Fatalf("err = %v", err)
				}
				if hint := failure.Hint(err, "x"); hint != "Try again later." {
					t.Fatalf("a person reads %q", hint)
				}
			}
		})
	}
}

func TestACheckWhileOneRunsTakesItsAnswer(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	asked, began, answer := heldRelease(t, time.Minute, false)
	ctx, leave := context.WithCancel(context.Background())
	first := check(ctx, s)
	inTime(t, "the check to begin", began)
	second := check(context.Background(), s)
	waitFor(t, func() bool {
		s.upd.checkMu.Lock()
		defer s.upd.checkMu.Unlock()
		c := s.upd.checks[store.UpdateChannelStable]
		return c != nil && c.waiting == 2
	})
	// The one who asked first leaves at once, and takes nobody's answer with them.
	leave()
	if err := inTime(t, "a caller who left", first).err; status.Code(err) != codes.Canceled {
		t.Fatalf("err = %v", err)
	}
	close(answer)
	if got := inTime(t, "the answer", second); got.err != nil || got.rel.GetLatestVersion() != "v9.9.9" {
		t.Fatalf("answer = %v, %v", got.rel, got.err)
	}
	if asked.Load() != 1 {
		t.Errorf("GitHub was asked %d times, want once", asked.Load())
	}
	// It is over: a forced check asks again.
	if got := inTime(t, "the next check", check(context.Background(), s)); got.err != nil || asked.Load() != 2 {
		t.Errorf("next check: %v, GitHub asked %d times", got.err, asked.Load())
	}
}

func TestACheckNobodyWaitsForEnds(t *testing.T) {
	s := newTestServer(t)
	s.upd = &updates{}
	asked, began, answer := heldRelease(t, time.Minute, false)
	ctx, leave := context.WithCancel(context.Background())
	only := check(ctx, s)
	inTime(t, "the check to begin", began)
	s.upd.checkMu.Lock()
	c := s.upd.checks[store.UpdateChannelStable]
	s.upd.checkMu.Unlock()
	leave()
	inTime(t, "the caller", only)
	inTime(t, "the request to end", c.done)
	close(answer)
	if got := inTime(t, "a new check", check(context.Background(), s)); got.err != nil || asked.Load() != 2 {
		t.Errorf("a check after it: %v, GitHub asked %d times", got.err, asked.Load())
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(giveUp); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still waiting")
		}
	}
}

func TestDialingForAnUpdateHasALimit(t *testing.T) {
	release := make(chan struct{})
	late, other := net.Pipe()
	defer other.Close()
	dial := dialWithin(50*time.Millisecond, func(context.Context, string, string) (net.Conn, error) {
		<-release // as Xray does while it applies a change
		return late, nil
	})
	done := make(chan error, 1)
	go func() { _, err := dial(context.Background(), "tcp", "example.com:443"); done <- err }()
	if err := inTime(t, "the dial", done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	close(release)
	closed := make(chan error, 1)
	go func() { _, err := other.Read(make([]byte, 1)); closed <- err }()
	if err := inTime(t, "the late connection to be closed", closed); err != io.EOF {
		t.Fatalf("err = %v", err)
	}
}

// The limits of an update end a request by its context. That has to end one that waits
// inside Xray too, which keeps a silent connection for minutes.
func TestGivingUpEndsARequestThroughTheProxy(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "part")
		w.(http.Flusher).Flush()
		<-end
	}))
	defer srv.Close()
	defer close(end)
	c, closeClients := s.clients()
	defer closeClients()
	if c.Proxy == nil {
		t.Fatal("no proxy client while Xray runs")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Proxy.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := resp.Body.Read(make([]byte, 1)); read <- err }()
	select {
	case err := <-read:
		t.Fatalf("the read ended before anyone gave up: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if err := inTime(t, "the read inside Xray", read); err == nil {
		t.Fatal("no error")
	}
}

// geoRelease serves geo data to this daemon's updates. While held it stops in the body.
func geoRelease(t *testing.T, geoip, geosite []byte) (held *atomic.Bool, ranges func() []string) {
	t.Helper()
	held = &atomic.Bool{}
	end := make(chan struct{})
	files := map[string][]byte{"geoip.dat": geoip, "geosite.dat": geosite}
	for name, body := range map[string][]byte{"geoip.dat": geoip, "geosite.dat": geosite} {
		files[name+".sha256sum"] = fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(body), name)
	}
	var mu sync.Mutex
	var asked []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(name, "repos/") {
			rel := update.Release{Tag: "20270101"}
			for name, body := range files {
				rel.Assets = append(rel.Assets, update.Asset{Name: name, URL: srv.URL + "/" + name, Size: int64(len(body))})
			}
			json.NewEncoder(w).Encode(rel)
			return
		}
		if name == "geosite.dat" {
			mu.Lock()
			asked = append(asked, r.Header.Get("Range"))
			mu.Unlock()
			if held.Load() {
				w.Write(files[name][:3])
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-end:
				}
				return
			}
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(files[name]))
	}))
	t.Cleanup(func() { close(end); srv.Close() })
	old := directUpdateClient
	directUpdateClient = &http.Client{Transport: toServer(strings.TrimPrefix(srv.URL, "http://"))}
	t.Cleanup(func() { directUpdateClient = old })
	return held, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

// toServer sends every request to one local server, GitHub's too.
type toServer string

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", string(s)
	return http.DefaultTransport.RoundTrip(r)
}

func finished(t *testing.T, r *update.Runner) *pb.UpdateJob {
	t.Helper()
	waitFor(t, func() bool { return update.Finished(r.Snapshot().State) })
	return r.Snapshot()
}

// A geo refresh nobody watches must not keep every other update out.
func TestABackgroundGeoRefreshThatIsStuckLetsGo(t *testing.T) {
	s, geoDir := geoServer(t, []string{"ir"}, []string{"google"})
	ip, err := os.ReadFile(filepath.Join(geoDir, "geoip.dat"))
	if err != nil {
		t.Fatal(err)
	}
	site, err := os.ReadFile(filepath.Join(geoDir, "geosite.dat"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geoDir, "geosite.dat"), nil, 0o644); err != nil { // outdated
		t.Fatal(err)
	}
	held, ranges := geoRelease(t, ip, site)
	held.Store(true)
	old := geoBackgroundLimit
	geoBackgroundLimit = 300 * time.Millisecond
	defer func() { geoBackgroundLimit = old }()
	s.initUpdates(s.dir)

	if _, err := s.upd.geo.Start(s.geoTask(true, "background", false)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(ranges()) > 0 })
	if _, err := s.lockUpdate(); err == nil {
		t.Fatal("the running refresh doesn't hold the update lock, so this test proves nothing")
	}
	if job := finished(t, s.upd.geo); job.State != pb.UpdateState_UPDATE_STATE_FAILED || job.Error != failure.DownloadStopped {
		t.Fatalf("job = %v %q", job.State, job.Error)
	}
	release, err := s.lockUpdate()
	if err != nil {
		t.Fatalf("another update is still kept out: %v", err)
	}
	release()

	// The next check tries again, and goes on from what arrived.
	held.Store(false)
	geoBackgroundLimit = time.Minute
	if _, err := s.upd.geo.Start(s.geoTask(true, "background", false)); err != nil {
		t.Fatal(err)
	}
	if job := finished(t, s.upd.geo); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("next refresh = %v %q", job.State, job.Error)
	}
	if got := ranges(); len(got) != 2 || got[1] != "bytes=3-" {
		t.Errorf("ranges asked for: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(geoDir, "geosite.dat")); !bytes.Equal(got, site) {
		t.Error("the new geo data isn't installed")
	}
}
