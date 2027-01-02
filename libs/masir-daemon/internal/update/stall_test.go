package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// giveUp is when a test calls a wait endless.
const giveUp = 5 * time.Second

func shortStall(t *testing.T, limit time.Duration) {
	t.Helper()
	old := stallLimit
	stallLimit = limit
	t.Cleanup(func() { stallLimit = old })
}

// within fails the test when fn is still waiting after giveUp.
func within(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(giveUp):
		t.Fatal("still waiting for a server that sends nothing")
		return nil
	}
}

// stalling is a server that keeps its connections open and sends nothing once it has sent
// the first bytes of body: none of them, and no headers either, when sends is zero.
type stalling struct {
	url string

	mu     sync.Mutex
	ranges []string
	sends  int // -1 serves all of it
}

func (s *stalling) set(sends int) { s.mu.Lock(); s.sends = sends; s.mu.Unlock() }
func (s *stalling) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ranges...)
}

func stallingServer(t *testing.T, body []byte, sends int) *stalling {
	t.Helper()
	s := &stalling{sends: sends}
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.ranges = append(s.ranges, r.Header.Get("Range"))
		sends := s.sends
		s.mu.Unlock()
		if sends < 0 {
			http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
			return
		}
		if sends > 0 {
			from := 0
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from); err == nil {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(body)-1, len(body)))
				w.WriteHeader(http.StatusPartialContent)
			}
			w.Write(body[from:min(from+sends, len(body))])
			w.(http.Flusher).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-end:
		}
	}))
	s.url = srv.URL
	t.Cleanup(func() { close(end); srv.Close() })
	return s
}

// to is a client whose requests all go to another server than they name: a path of its own.
func to(server string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Host = strings.TrimPrefix(server, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})}
}

func TestADownloadThatBringsNothingEnds(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	body := bytes.Repeat([]byte("m"), 4096)
	for name, sends := range map[string]int{"before the headers": 0, "in the body": 1000} {
		t.Run(name, func(t *testing.T) {
			srv := stallingServer(t, body, sends)
			path := filepath.Join(t.TempDir(), "f")
			c := Clients{Direct: http.DefaultClient}
			err := within(t, func() error { return download(context.Background(), c, srv.url, path, func(int64) {}) })
			if !errors.Is(err, ErrStalled) || err.Error() != failure.DownloadStopped {
				t.Fatalf("err = %v", err)
			}
			if errors.Is(err, context.Canceled) {
				t.Error("a stall reads as the person's own cancellation")
			}
			if got := fileSize(path); got != int64(sends) {
				t.Fatalf("%d bytes kept, want %d", got, sends)
			}
			// Trying again goes on from what arrived.
			srv.set(-1)
			if err := within(t, func() error { return download(context.Background(), c, srv.url, path, func(int64) {}) }); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, body) {
				t.Errorf("%d bytes after the retry, want the whole file", len(got))
			}
			if asked := srv.asked(); sends > 0 && asked[len(asked)-1] != fmt.Sprintf("bytes=%d-", sends) {
				t.Errorf("ranges asked for: %q", asked)
			}
		})
	}
}

func TestAStalledDownloadGoesOnOnTheOtherPath(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	body := bytes.Repeat([]byte("masir"), 1000)
	for _, resting := range []bool{false, true} {
		t.Run(fmt.Sprintf("proxy resting %v", resting), func(t *testing.T) {
			dead, good := stallingServer(t, body, 1000), stallingServer(t, body, -1)
			c := Clients{Proxy: to(dead.url), Direct: to(good.url), Rest: &Rest{}}
			if resting {
				c.Proxy, c.Direct = c.Direct, c.Proxy
				c.Rest.Start()
			}
			path := filepath.Join(t.TempDir(), "f")
			if err := within(t, func() error {
				return download(context.Background(), c, "http://127.0.0.1/f", path, func(int64) {})
			}); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, body) {
				t.Errorf("%d bytes, want the whole file", len(got))
			}
			if asked := good.asked(); len(asked) != 1 || asked[0] != "bytes=1000-" {
				t.Errorf("the other path was asked for %q, want the rest", asked)
			}
			if c.Rest.Resting() == resting {
				t.Error("the path that answered should go first next")
			}
		})
	}
}

func TestADownloadStalledOnBothPathsKeepsWhatArrived(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	body := bytes.Repeat([]byte("masir"), 1000)
	proxy, direct := stallingServer(t, body, 1000), stallingServer(t, body, 500)
	c := Clients{Proxy: to(proxy.url), Direct: to(direct.url), Rest: &Rest{}}
	path := filepath.Join(t.TempDir(), "f")
	err := within(t, func() error {
		return download(context.Background(), c, "http://127.0.0.1/f", path, func(int64) {})
	})
	if err == nil || err.Error() != failure.DownloadStopped {
		t.Fatalf("err = %v", err)
	}
	if got := fileSize(path); got != 1500 {
		t.Errorf("%d bytes kept, want those of both paths", got)
	}
	// One that stalls while the other can't be reached at all has stopped too.
	refused := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("filtered") })}
	c = Clients{Proxy: to(proxy.url), Direct: refused, Rest: &Rest{}}
	err = within(t, func() error {
		return download(context.Background(), c, "http://127.0.0.1/f", path, func(int64) {})
	})
	if !errors.Is(err, ErrStalled) || err.Error() != failure.DownloadStopped {
		t.Errorf("err = %v", err)
	}
	var detail interface{ Detail() string }
	if !errors.As(err, &detail) || !strings.Contains(detail.Detail(), "filtered") {
		t.Errorf("the log doesn't say what the other path answered: %v", err)
	}
}

// Only silence ends a download: one that is slow may take as long as it needs.
func TestASlowDownloadThatMovesIsNotCut(t *testing.T) {
	const limit = 400 * time.Millisecond
	shortStall(t, limit)
	const chunks = 16
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range chunks {
			w.Write([]byte("m"))
			w.(http.Flusher).Flush()
			time.Sleep(limit / 8)
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "f")
	start := time.Now()
	if err := download(context.Background(), Clients{Direct: http.DefaultClient}, srv.URL, path, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < limit*3/2 {
		t.Fatalf("took %s, which proves nothing about a limit of %s", took, limit)
	}
	if got := fileSize(path); got != chunks {
		t.Errorf("%d bytes, want %d", got, chunks)
	}
}

func TestSmallRequestsThatBringNothingEnd(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	for name, sends := range map[string]int{"before the headers": 0, "in the body": 5} {
		t.Run(name, func(t *testing.T) {
			srv := stallingServer(t, []byte(`{"tag_name":"v1.0.0"}`), sends)
			c := Clients{Direct: http.DefaultClient}
			if err := within(t, func() error { _, err := fetchSmall(context.Background(), c, srv.url); return err }); !errors.Is(err, ErrStalled) {
				t.Errorf("checksum list: %v", err)
			}
			old := apiBase
			apiBase = srv.url
			defer func() { apiBase = old }()
			if err := within(t, func() error { _, err := Latest(context.Background(), c, ReleaseRepo); return err }); !errors.Is(err, ErrStalled) {
				t.Errorf("release: %v", err)
			}
		})
	}
}

// A check has one limit for both paths. A proxy that holds the request must leave the direct
// path some of it.
func TestAPathThatHoldsACheckLeavesTimeForTheOther(t *testing.T) {
	body := []byte(`{"tag_name":"v1.0.0"}`)
	dead, good := stallingServer(t, body, 0), stallingServer(t, body, -1)
	old := apiBase
	apiBase = "http://127.0.0.1"
	defer func() { apiBase = old }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c := Clients{Proxy: to(dead.url), Direct: to(good.url), Rest: &Rest{}}
	var rel *Release
	if err := within(t, func() (err error) { rel, err = Latest(ctx, c, ReleaseRepo); return err }); err != nil || rel.Tag != "v1.0.0" {
		t.Fatalf("release %v, %v", rel, err)
	}
}

// stalledMasir publishes a release whose archive stops after sends bytes, and a job for it.
func stalledMasir(t *testing.T, sends int) (*Runner, Task, *stalling, string) {
	t.Helper()
	t.Setenv("MASIR_UPDATE_ALLOW_UNSIGNED", "1")
	gh := newFakeGitHub(t)
	name := ArchiveName("v0.2.0", runtime.GOOS, runtime.GOARCH)
	tgz := archive(t, name, map[string]string{exe("masir"): strings.Repeat("new masir ", 2000)})
	srv := stallingServer(t, tgz, sends)
	gh.publish(ReleaseRepo, "v0.2.0", map[string][]byte{name: tgz, "checksums.txt": []byte(sum(tgz) + "  " + name + "\n")})
	rel := gh.releases[ReleaseRepo]
	for i, a := range rel.Assets {
		if a.Name == name {
			rel.Assets[i].URL = srv.url
		}
	}
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old masir"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	return r, Masir{Clients: clients(), Current: "0.1.0", Binary: bin, WorkDir: r.workDir}.Run, srv, filepath.Join(r.workDir, "v0.2.0", name)
}

func TestAStalledMasirUpdateFailsAndARetryGoesOn(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	r, task, srv, part := stalledMasir(t, 100)
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	if job := wait(t, r); job.State != pb.UpdateState_UPDATE_STATE_FAILED || job.Error != failure.DownloadStopped {
		t.Fatalf("job = %v %q", job.State, job.Error)
	}
	if fileSize(part) != 100 {
		t.Fatalf("%d bytes kept, want 100", fileSize(part))
	}
	srv.set(-1)
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	if job := wait(t, r); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry = %v %q", job.State, job.Error)
	}
	if asked := srv.asked(); asked[len(asked)-1] != "bytes=100-" {
		t.Errorf("ranges asked for: %q", asked)
	}
}

func TestPauseAndStopWorkWhileADownloadStalls(t *testing.T) {
	shortStall(t, time.Hour)
	r, task, _, part := stalledMasir(t, 100)
	if _, err := r.Start(task); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(giveUp); fileSize(part) < 100; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing arrived")
		}
	}
	if err := within(t, func() error { _, err := r.Pause(); return err }); err != nil || r.Snapshot().State != pb.UpdateState_UPDATE_STATE_PAUSED {
		t.Fatalf("pause: %v, %v", r.Snapshot().State, err)
	}
	if _, err := r.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := within(t, func() error { _, err := r.Stop(); return err }); err != nil || r.Snapshot().State != pb.UpdateState_UPDATE_STATE_STOPPED {
		t.Fatalf("stop: %v, %v", r.Snapshot().State, err)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf("the partial file is still there: %v", err)
	}
}

// Both paths bring nothing: GitHub was reached, so the app must not say that it wasn't.
func TestAStalledPackageDownloadIsNotUnreachable(t *testing.T) {
	shortStall(t, 100*time.Millisecond)
	pkg := []byte(strings.Repeat("masir package ", 100))
	base, _ := releaseServer(t, pkg, pkg)
	srv := stallingServer(t, pkg, 100)
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, fetchName) {
			r = r.Clone(r.Context())
			r.URL.Host = strings.TrimPrefix(srv.url, "http://")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	dir := t.TempDir()
	req := fetchReq(base, dir)
	req.Clients = Clients{Direct: hc, Proxy: hc, Rest: &Rest{}}
	fetch := func() error {
		_, err := FetchDesktopPackage(context.Background(), req, func(int64, int64) {})
		return err
	}
	if err := within(t, fetch); !errors.Is(err, ErrStalled) || errors.Is(err, ErrReleaseUnreachable) || errors.Is(err, ErrPackageMismatch) {
		t.Fatalf("err = %v", err)
	}
	if got := fileSize(filepath.Join(dir, fetchName)); got != 200 {
		t.Fatalf("%d bytes kept, want those of both paths", got)
	}
	srv.set(-1)
	if err := within(t, fetch); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if asked := srv.asked(); asked[len(asked)-1] != "bytes=200-" {
		t.Errorf("ranges asked for: %q", asked)
	}
}
