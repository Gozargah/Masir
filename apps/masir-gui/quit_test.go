package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// packaged makes the test binary look like a build from mygo build, which is
// the only kind of build that disconnects on quit.
func packaged(t *testing.T) {
	t.Helper()
	t.Setenv("MYGO_ENV", "production")
}

// Quitting a connected app turns masir off as `masir disconnect` does.
func TestQuittingDisconnects(t *testing.T) {
	packaged(t)
	f := ukServers()
	f.status.Settings.Power = true
	a := newTestApp(f)

	a.disconnectOnQuit()

	if !f.called("power off") {
		t.Fatalf("quitting did not turn masir off: %v", f.calls)
	}
	// `masir disconnect` only changes power, so Always-on Proxy keeps its port up.
	if f.called("tun") {
		t.Errorf("a quit changed the tunnel setting: %v", f.calls)
	}
}

// Quitting with Disconnect on Quit turned off leaves masir on.
func TestQuittingDisabledKeepsMasirOn(t *testing.T) {
	packaged(t)
	f := ukServers()
	f.status.Settings.Power = true
	a := newTestApp(f)
	a.setDisconnectOnQuit(false)

	a.disconnectOnQuit()

	if f.called("power off") {
		t.Fatalf("quitting with disconnect on quit disabled turned masir off: %v", f.calls)
	}
}

// A quit while masir is off writes nothing at all.
func TestQuittingWhenOffSendsNothing(t *testing.T) {
	packaged(t)
	f := ukServers()
	a := newTestApp(f)

	a.disconnectOnQuit()

	if f.called("power off") || f.called("tun") {
		t.Fatalf("quitting while off called the daemon: %v", f.calls)
	}
}

// An update relaunches the app, which is not the person leaving: masir stays on.
func TestAnUpdateRelaunchKeepsMasirOn(t *testing.T) {
	packaged(t)
	f := ukServers()
	f.status.Settings.Power = true
	a := newTestApp(f)
	a.updates.state.relaunching = true
	a.refreshUI()

	a.disconnectOnQuit()

	if f.called("power off") {
		t.Fatalf("an update relaunch turned masir off: %v", f.calls)
	}
}

// The quit must not wait on a daemon that cannot answer: a failed disconnect is logged
// and the app still exits.
func TestAFailedQuitDisconnectDoesNotHoldTheQuit(t *testing.T) {
	packaged(t)
	f := ukServers()
	f.status.Settings.Power = true
	f.failPow = errors.New("the daemon went away")
	a := newTestApp(f)

	a.disconnectOnQuit() // returns instead of panicking or waiting

	if !f.called("power off") {
		t.Fatalf("the disconnect was not attempted: %v", f.calls)
	}
}

// A development build quits without turning masir off: the next run should
// find the daemon it was using.
func TestQuittingInDevKeepsMasirOn(t *testing.T) {
	t.Setenv("MYGO_ENV", "development")
	f := ukServers()
	f.status.Settings.Power = true
	a := newTestApp(f)

	a.disconnectOnQuit()

	if f.called("power off") {
		t.Fatalf("a dev quit turned masir off: %v", f.calls)
	}
}

// slowPower is a daemon that takes a while over a power change.
type slowPower struct {
	*fakeDaemon
	began, answer chan struct{}
}

func (d *slowPower) SetPower(ctx context.Context, r *pb.SetPowerRequest, o ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	if r.On {
		close(d.began)
		<-d.answer
	}
	return d.fakeDaemon.SetPower(ctx, r, o...)
}

// A quit right after On and Off: the daemon is still turning on, the Off waits behind it,
// and the last status says off. masir must still end up off.
func TestQuittingWaitsForAPowerChangeOnItsWay(t *testing.T) {
	packaged(t)
	f := ukServers()
	a := newTestApp(f)
	d := &slowPower{f, make(chan struct{}), make(chan struct{})}
	a.d = d
	release := held(a)
	a.setPower(true)
	a.setPower(false)
	over := make(chan struct{})
	go func() { defer close(over); _ = a.power(true) }()
	<-d.began
	time.AfterFunc(50*time.Millisecond, func() { close(d.answer) })

	a.disconnectOnQuit()

	<-over
	release()
	if got := powerCalls(f); got != "on off" {
		t.Fatalf("the daemon was asked %q, want one off, last", got)
	}
}

// A change that still needs the main thread can't be waited for from it, and must not
// reach the daemon once the quit has turned masir off.
func TestQuittingStopsAPowerChangeThatNeedsTheMainThread(t *testing.T) {
	packaged(t)
	f := ukServers()
	a := newTestApp(f)
	release := held(a)
	a.setPower(true)
	asked, quit := make(chan struct{}), make(chan struct{})
	post := a.post
	a.post = func(fn func()) { close(asked); <-quit; post(fn) }
	over := make(chan error)
	go func() { over <- a.power(true) }()
	<-asked

	start := time.Now()
	a.disconnectOnQuit()
	if took := time.Since(start); took >= quitTimeout {
		t.Fatalf("the quit was held for %v", took)
	}
	close(quit)
	if err := <-over; !errors.Is(err, errQuitting) {
		t.Fatalf("the change ended with %v", err)
	}
	a.post = post
	release()
	if got := powerCalls(f); got != "off" {
		t.Fatalf("the daemon was asked %q, want only the quit's off", got)
	}
}

// On, chosen while an Off was out, is queued. It must not follow the quit's Off.
func TestQuittingDropsAQueuedPowerChoice(t *testing.T) {
	packaged(t)
	f, a := connectedApp()
	var call func()
	a.async = func(fn func()) { call = fn }
	a.setPower(false)
	post := a.post
	var late []func()
	a.post = func(fn func()) { late = append(late, fn) }
	call() // the daemon is off; the main thread has yet to hear
	a.setPower(true)

	a.disconnectOnQuit()

	a.post, call = post, nil
	for _, fn := range late {
		fn()
	}
	if call != nil {
		t.Fatal("the queued choice was sent after the quit")
	}
	if got := powerCalls(f); got != "off off" {
		t.Fatalf("the daemon was asked %q", got)
	}
}

// startingDaemon answers nothing until it is up, like a socket nobody listens on yet.
type startingDaemon struct {
	*fakeDaemon
	up <-chan struct{}
}

func (d *startingDaemon) SetPower(ctx context.Context, r *pb.SetPowerRequest, o ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	wait := false
	for _, opt := range o {
		if f, ok := opt.(grpc.FailFastCallOption); ok {
			wait = !f.FailFast
		}
	}
	select {
	case <-d.up:
		return d.fakeDaemon.SetPower(ctx, r, o...)
	default:
	}
	if !wait {
		return nil, errors.New("no daemon answers")
	}
	select {
	case <-d.up:
		return d.fakeDaemon.SetPower(ctx, r, o...)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A quit while On is still starting the daemon: it comes up with the power it saved, so it
// has to hear the Off.
func TestQuittingTurnsOffADaemonThatIsStarting(t *testing.T) {
	packaged(t)
	f := ukServers()
	a := newTestApp(f)
	up := make(chan struct{})
	a.d = &startingDaemon{f, up}
	held(a)
	a.setPower(true)
	time.AfterFunc(50*time.Millisecond, func() { close(up) })

	a.disconnectOnQuit()

	if got := powerCalls(f); got != "off" {
		t.Fatalf("the daemon was asked %q, want the quit's off", got)
	}
}

// With nothing being started, a daemon that is gone doesn't hold the quit.
func TestQuittingDoesNotWaitForADaemonThatIsGone(t *testing.T) {
	packaged(t)
	f := ukServers()
	f.status.Settings.Power = true
	a := newTestApp(f)
	a.d = &startingDaemon{f, make(chan struct{})}

	start := time.Now()
	a.disconnectOnQuit()
	if took := time.Since(start); took >= quitTimeout {
		t.Fatalf("the quit was held for %v", took)
	}
}

// The app is gone before a busy daemon gets to the Off, which mustn't be dropped for it.
func TestAQuitsOffIsMarkedAsTheLastWord(t *testing.T) {
	packaged(t)
	f := &lastWordDaemon{fakeDaemon: ukServers()}
	f.status.Settings.Power = true
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.disconnectOnQuit()
	a.powerClosed.Store(false)
	a.setPower(false)
	if len(f.marked) != 2 || !f.marked[0] || f.marked[1] {
		t.Fatalf("marked = %v, want the quit's Off and not the switch's", f.marked)
	}
}

type lastWordDaemon struct {
	*fakeDaemon
	marked []bool
}

func (f *lastWordDaemon) SetPower(ctx context.Context, r *pb.SetPowerRequest, _ ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	sent, _ := metadata.FromOutgoingContext(ctx)
	f.marked = append(f.marked, client.IsLastWord(metadata.NewIncomingContext(ctx, sent)))
	return &pb.SetPowerResponse{}, nil
}
