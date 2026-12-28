package hold

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// TestMain lets the test binary stand in for a masir that Start runs.
func TestMain(m *testing.M) {
	switch os.Getenv("HOLD_TEST_CHILD") {
	case "holding":
		os.Stdout.WriteString("[Info] a library's log\n" + sayHolding + "\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	case "idle":
		os.Stdout.WriteString(sayIdle + "\n")
		os.Exit(0)
	case "unknown":
		os.Stdout.WriteString("masir: unknown command\n")
		os.Exit(1)
	case "silent":
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRunSaysWhyItCannotHold(t *testing.T) {
	oldAsk, oldOpen, oldLock := askStatus, openBlock, takeLock
	defer func() { askStatus, openBlock, takeLock = oldAsk, oldOpen, oldLock }()
	askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
		return status(1, true, true, true), nil
	}
	unlocked := false
	takeLock = func(context.Context) (func(), error) { return func() { unlocked = true }, nil }
	openBlock = func(bool) (io.Closer, error) { return nil, errors.New("no adapter") }
	var out output
	if err := Run(t.Context(), Options{Ready: &out}); err == nil || out.String() != "no adapter\n" || !unlocked {
		t.Fatal(err, out.String(), unlocked)
	}
}

type output struct{ strings.Builder }

func (*output) Close() error { return nil }

type closer struct{ closed *int }

func (c closer) Close() error { *c.closed++; return nil }

// daemon answers askStatus as the daemons before and after a restart would.
type daemon struct {
	began time.Time
	at    func(time.Duration) *pb.Status // nil when no daemon answers
}

func (d *daemon) ask(context.Context, string, time.Duration) (*pb.Status, error) {
	if st := d.at(time.Since(d.began)); st != nil {
		return st, nil
	}
	return nil, errors.New("no daemon")
}

func status(started int64, tunRunning, power, tun bool) *pb.Status {
	return &pb.Status{StartedAtMs: started, TunRunning: tunRunning, Settings: &pb.Settings{Power: power, Tun: tun}}
}

func TestRun(t *testing.T) {
	old := status(1, true, true, true)
	for name, tc := range map[string]struct {
		at        func(time.Duration) *pb.Status
		said      string
		held      time.Duration // at least, and not a second more
		recovered int
	}{
		"no tunnel": {func(time.Duration) *pb.Status { return status(1, false, true, false) }, sayIdle, 0, 0},
		"no daemon": {func(time.Duration) *pb.Status { return nil }, sayIdle, 0, 0},
		"tunnel back": {func(d time.Duration) *pb.Status {
			switch {
			case d < time.Second:
				return old // it still runs, and must not count as the new one
			case d < 3*time.Second:
				return nil
			case d < 5*time.Second:
				return status(2, false, true, true)
			}
			return status(2, true, true, true)
		}, sayHolding, 5 * time.Second, 0},
		"turned off meanwhile": {func(d time.Duration) *pb.Status {
			if d < 2*time.Second {
				return old
			}
			return status(2, false, false, true)
		}, sayHolding, 2 * time.Second, 1},
		"never comes back": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return nil
		}, sayHolding, Limit, 1},
		"comes back without its tunnel": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return status(2, false, true, true)
		}, sayHolding, Limit, 1},
		"restart never happens": {func(time.Duration) *pb.Status { return old }, sayHolding, Limit, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opened, closed, unlocked, recovered := 0, 0, 0, 0
				defer func(a, b, c, d any) {
					askStatus = a.(func(context.Context, string, time.Duration) (*pb.Status, error))
					openBlock = b.(func(bool) (io.Closer, error))
					takeLock = c.(func(context.Context) (func(), error))
					recoverDNS = d.(func() error)
				}(askStatus, openBlock, takeLock, recoverDNS)
				d := &daemon{began: time.Now(), at: tc.at}
				askStatus = d.ask
				openBlock = func(bool) (io.Closer, error) { opened++; return closer{&closed}, nil }
				takeLock = func(context.Context) (func(), error) { return func() { unlocked++ }, nil }
				recoverDNS = func() error {
					if closed != 0 {
						t.Error("DNS was restored after traffic was let go")
					}
					recovered++
					return nil
				}
				var out output
				if err := Run(t.Context(), Options{Ready: &out}); err != nil {
					t.Fatal(err)
				}
				if got := strings.TrimSpace(out.String()); got != tc.said {
					t.Errorf("said %q, want %q", got, tc.said)
				}
				want := 0
				if tc.said == sayHolding {
					want = 1
				}
				if opened != want || closed != want || unlocked != want {
					t.Errorf("opened %d, closed %d, unlocked %d, want %d", opened, closed, unlocked, want)
				}
				if took := time.Since(d.began); took < tc.held || took > tc.held+time.Second {
					t.Errorf("held for %s, want %s", took, tc.held)
				}
				if recovered != tc.recovered {
					t.Errorf("DNS restored %d times, want %d", recovered, tc.recovered)
				}
			})
		})
	}
}

func TestStart(t *testing.T) {
	child := func(mode string) *exec.Cmd {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "HOLD_TEST_CHILD="+mode)
		cmd.SysProcAttr = detached()
		return cmd
	}
	t.Run("holding", func(t *testing.T) {
		cmd := child("holding")
		h, err := start(cmd, 10*time.Second)
		if err != nil || h == nil {
			t.Fatal(h, err)
		}
		h.Release()
		waitGone(t, h)
	})
	t.Run("idle", func(t *testing.T) {
		if h, err := start(child("idle"), 10*time.Second); h != nil || err != nil {
			t.Fatal(h, err)
		}
	})
	t.Run("a masir without the command", func(t *testing.T) {
		if h, err := start(child("unknown"), 10*time.Second); h != nil || err == nil || err.Error() != "masir: unknown command" {
			t.Fatal(h, err)
		}
	})
	t.Run("hangs", func(t *testing.T) {
		cmd := child("silent")
		if h, err := start(cmd, 200*time.Millisecond); h != nil || err == nil {
			t.Fatal(h, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if h, err := Start(os.Args[0]+"-missing", "501", nil); h != nil || err == nil {
			t.Fatal(h, err)
		}
	})
	(*Held)(nil).Release()
}

func waitGone(t *testing.T, h *Held) {
	t.Helper()
	select {
	case <-h.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the hold is still running")
	}
}

func TestRoutesWinOverTheDaemons(t *testing.T) {
	want := []string{"0.0.0.0/1", "128.0.0.0/1", "::/1", "8000::/1"}
	for _, goos := range []string{"linux", "windows"} {
		if got := routes(goos); !slices.Equal(got, want) {
			t.Errorf("%s: %v", goos, got)
		}
	}
	mac := routes("darwin")
	if len(mac) != 32 {
		t.Fatalf("%d routes: %v", len(mac), mac)
	}
	for _, r := range []string{"1.0.0.0/9", "1.128.0.0/9", "128.0.0.0/2", "192.0.0.0/2", "100::/9", "180::/9", "8000::/2", "c000::/2"} {
		if !slices.Contains(mac, r) {
			t.Errorf("no route for %s in %v", r, mac)
		}
	}
}

func TestOnlyWindowsBlocksDNSItself(t *testing.T) {
	for goos, want := range map[string]int{"darwin": 0, "linux": 0, "windows": 1} {
		if got := len(config(goos, "x", true).AutoSystemWfpBlockLeak); got != want {
			t.Errorf("%s: %d", goos, got)
		}
		if got := len(config(goos, "x", false).AutoSystemWfpBlockLeak); got != 0 {
			t.Errorf("%s without KeepDNS: %d", goos, got)
		}
	}
	// Xray refuses the filter without a resolver inside the TUN.
	if c := config("windows", "x", true); len(c.DNS) != 1 {
		t.Errorf("DNS = %v", c.DNS)
	}
	if c := config("linux", "x", true); len(c.Gateway) != 0 {
		t.Errorf("Linux connections would keep the hold's address: %v", c.Gateway)
	}
}
