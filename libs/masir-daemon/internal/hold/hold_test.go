package hold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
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
	defer restoreSeams()()
	askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
		return status(1, true, true, true), nil
	}
	locks := 0
	takeLock = func(context.Context) (func(), error) { locks++; return nil, errors.New("already held") }
	openBlock = func(bool) (io.Closer, error) { return nil, errors.New("no adapter") }
	var out output
	if err := Run(t.Context(), Options{Ready: &out}); err == nil || out.String() != "no adapter\n" || locks != 0 {
		t.Fatal(err, out.String(), locks)
	}

	asked := askStatus
	askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
		return nil, grpcstatus.Error(codes.DeadlineExceeded, "busy")
	}
	out.Reset()
	if err := Run(t.Context(), Options{Ready: &out}); err == nil || strings.TrimSpace(out.String()) == sayIdle {
		t.Fatal("a busy daemon passes for one without a tunnel", err, out.String())
	}
	askStatus = asked

	closed := 0
	openBlock = func(bool) (io.Closer, error) { return closer{&closed}, nil }
	out.Reset()
	if err := Run(t.Context(), Options{Ready: &out}); err == nil || out.String() != "already held\n" || closed != 1 {
		t.Fatal(err, out.String(), closed)
	}

	// Whoever asked for it gave up while the TUN was opening. A lock would make the daemon
	// leave its DNS to nobody.
	locks = 0
	ctx, cancel := context.WithCancel(t.Context())
	openBlock = func(bool) (io.Closer, error) { cancel(); return closer{&closed}, nil }
	if err := Run(ctx, Options{Ready: &out}); err == nil || locks != 0 || closed != 2 {
		t.Fatal(err, locks, closed)
	}
}

func restoreSeams() func() {
	a, b, c, d, e := askStatus, openBlock, takeLock, recoverDNS, exit
	return func() { askStatus, openBlock, takeLock, recoverDNS, exit = a, b, c, d, e }
}

func TestACleanupThatHangsEndsWithTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer restoreSeams()()
		began, closed := time.Now(), 0
		d := &daemon{began: began, at: func(d time.Duration) *pb.Status {
			if d < time.Second {
				return status(1, true, true, true)
			}
			return nil
		}}
		exited := make(chan struct{})
		askStatus = d.ask
		openBlock = func(bool) (io.Closer, error) { return closer{&closed}, nil }
		takeLock = func(context.Context) (func(), error) { return func() {}, nil }
		recoverDNS = func() error { <-exited; return nil }
		exit = func(int) { close(exited) }
		if err := Run(t.Context(), Options{Ready: new(output)}); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); closed != 1 || took > Limit+dnsLimit+time.Second {
			t.Fatal(closed, took)
		}
	})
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
		inUse     bool // the DNS, by a daemon that is taking it over
	}{
		"no tunnel": {at: func(time.Duration) *pb.Status { return status(1, false, true, false) }, said: sayIdle},
		"no daemon": {at: func(time.Duration) *pb.Status { return nil }, said: sayIdle},
		"tunnel on trial": {at: func(time.Duration) *pb.Status {
			st := status(1, true, true, true)
			st.TunTrialEndsAtMs = 1
			return st
		}, said: sayIdle},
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
		}, sayHolding, 5 * time.Second, 0, false},
		"turned off meanwhile": {func(d time.Duration) *pb.Status {
			if d < 2*time.Second {
				return old
			}
			return status(2, false, false, true)
		}, sayHolding, 2 * time.Second, 1, false},
		"never comes back": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return nil
		}, sayHolding, Limit, 1, false},
		"takes the DNS over before it serves": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return nil
		}, sayHolding, Limit, 1, true},
		"the old one doesn't get to its end": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return status(1, false, true, true)
		}, sayHolding, Limit, 1, false},
		"comes back without its tunnel": {func(d time.Duration) *pb.Status {
			if d < time.Second {
				return old
			}
			return status(2, false, true, true)
		}, sayHolding, Limit, 1, false},
		"restart never happens": {func(time.Duration) *pb.Status { return old }, sayHolding, Limit, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opened, closed, unlocked, recovered := 0, 0, 0, 0
				defer restoreSeams()()
				d := &daemon{began: time.Now(), at: tc.at}
				var held time.Duration
				askStatus = d.ask
				openBlock = func(bool) (io.Closer, error) { opened++; return closer{&closed}, nil }
				takeLock = func(context.Context) (func(), error) {
					return func() { unlocked++; held = time.Since(d.began) }, nil
				}
				recoverDNS = func() error {
					if closed != 1 || unlocked != 1 {
						t.Error("traffic waits for the DNS")
					}
					recovered++
					if tc.inUse {
						return fmt.Errorf("recover: %w", systemdns.ErrInUse)
					}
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
				if held < tc.held || held > tc.held+time.Second {
					t.Errorf("held for %s, want %s", held, tc.held)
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

type hangingCloser struct{ until chan struct{} }

func (c hangingCloser) Close() error { <-c.until; return nil }

func TestASlowMachineGetsMoreTime(t *testing.T) {
	for setup, want := range map[time.Duration]time.Duration{
		time.Second:      Limit,
		10 * time.Second: Limit,
		20 * time.Second: time.Minute,
	} {
		synctest.Test(t, func(t *testing.T) {
			defer restoreSeams()()
			closed := 0
			var held time.Time
			askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
				return status(1, true, true, true), nil // the new daemon never comes
			}
			openBlock = func(bool) (io.Closer, error) {
				time.Sleep(setup)
				held = time.Now()
				return closer{&closed}, nil
			}
			takeLock = func(context.Context) (func(), error) { return func() {}, nil }
			recoverDNS = func() error { return nil }
			if err := Run(t.Context(), Options{Ready: new(output)}); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(held); closed != 1 || took != want {
				t.Errorf("after a setup of %s it held for %s, want %s", setup, took, want)
			}
		})
	}
}

func TestATunThatHangsWhileOpeningDoesNotStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer restoreSeams()()
		exited := make(chan struct{})
		exit = func(int) { close(exited) }
		askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
			return status(1, true, true, true), nil
		}
		openBlock = func(bool) (io.Closer, error) { <-exited; return nil, errors.New("gone") }
		began := time.Now()
		if err := Run(t.Context(), Options{Ready: new(output)}); err == nil {
			t.Fatal("no error")
		}
		if took := time.Since(began); took != startTimeout {
			t.Fatalf("ended after %s, want %s", took, startTimeout)
		}
	})
}

func TestATunThatNobodyWaitsForDoesNotStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer restoreSeams()()
		exited := make(chan struct{})
		exit = func(int) { close(exited) }
		askStatus = func(context.Context, string, time.Duration) (*pb.Status, error) {
			return status(1, true, true, true), nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		openBlock = func(bool) (io.Closer, error) { cancel(); return hangingCloser{exited}, nil }
		began := time.Now()
		if err := Run(ctx, Options{Ready: new(output)}); err == nil {
			t.Fatal("no error")
		}
		if took := time.Since(began); took != closeLimit {
			t.Fatalf("ended after %s, want %s", took, closeLimit)
		}
	})
}
