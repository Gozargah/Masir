package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type offDaemon struct{ pb.DaemonServiceClient }

func (offDaemon) SetPower(context.Context, *pb.SetPowerRequest, ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	return &pb.SetPowerResponse{}, nil
}

func (offDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{Settings: &pb.Settings{}}}, nil
}

// leftBehind is a machine with what a killed daemon left. The result counts the times that
// masir asked for root to remove it.
func leftBehind(t *testing.T, left leftover.Found, terminal, silent bool, asRoot error) *int {
	t.Helper()
	oldFind, oldElevate, oldElevated, oldInteractive, oldSilent, oldClient := findLeftover, elevate, elevated, interactiveFn, canElevateSilentlyFn, cachedClient
	t.Cleanup(func() {
		findLeftover, elevate, elevated, interactiveFn, canElevateSilentlyFn, cachedClient = oldFind, oldElevate, oldElevated, oldInteractive, oldSilent, oldClient
	})
	asked := 0
	findLeftover = func(context.Context) leftover.Found { return left }
	elevated = func() bool { return false }
	interactiveFn = func() bool { return terminal }
	canElevateSilentlyFn = func() bool { return silent }
	cachedClient = offDaemon{}
	elevate = func(args ...string) error {
		if got := strings.Join(args, " "); got != "daemon cleanup" {
			t.Errorf("asked root for %q", got)
		}
		asked++
		if asRoot == nil {
			left = leftover.Found{}
		}
		return asRoot
	}
	return &asked
}

func disconnect(t *testing.T) (string, int) {
	t.Helper()
	code := 0
	out := printed(t, func() {
		if err := cmdDisconnect(args{}); err != nil {
			code = report(err)
		}
	})
	return out, code
}

const disconnected = "Disconnected. The daemon keeps running; `masir connect` turns it back on."

func TestDisconnectWithNothingLeftSaysWhatItAlwaysDid(t *testing.T) {
	asked := leftBehind(t, leftover.Found{}, true, false, nil)
	out, code := disconnect(t)
	if code != 0 || *asked != 0 || strings.Count(out, disconnected) != 1 || strings.Contains(out, "left") || strings.Contains(out, "warning") {
		t.Errorf("exit %d, asked %d times:\n%s", code, *asked, out)
	}
}

func TestDisconnectRepairsWhatAKilledDaemonBroke(t *testing.T) {
	broken := leftover.Found{DNS: true, Routes: true}
	for _, c := range []struct{ terminal, silent bool }{{true, false}, {true, true}, {false, true}} {
		asked := leftBehind(t, broken, c.terminal, c.silent, nil)
		out, code := disconnect(t)
		said, fixed, off := strings.Index(out, "names don't resolve"), strings.Index(out, "Name lookups use the network's own DNS again."), strings.Index(out, disconnected)
		if code != 0 || *asked != 1 || said < 0 || fixed < said || off < fixed {
			t.Errorf("%+v: exit %d, asked %d times:\n%s", c, code, *asked, out)
		}
		if !c.silent != strings.Contains(out, elevationAsk()) {
			t.Errorf("%+v: a password prompt has to be announced, and only that:\n%s", c, out)
		}
	}
}

// Without a daemon, disconnect starts one, and root's own repairs this as it starts.
func TestDisconnectNamesWhatTheNewDaemonRepaired(t *testing.T) {
	asked := leftBehind(t, leftover.Found{}, false, true, nil)
	looked := 0
	findLeftover = func(context.Context) leftover.Found {
		looked++
		return leftover.Found{DNS: looked == 1}
	}
	out, code := disconnect(t)
	if code != 0 || *asked != 0 || strings.Count(out, "names don't resolve") != 1 || !strings.Contains(out, "Name lookups use the network's own DNS again.") || !strings.Contains(out, disconnected) {
		t.Errorf("exit %d, asked %d times:\n%s", code, *asked, out)
	}
}

func TestDisconnectWithoutRootSaysHowToRepair(t *testing.T) {
	broken := leftover.Found{DNS: true}
	refused := needsTerminal("sudo", "let sudoers allow it with `NOPASSWD`", thisMasir([]string{"daemon", "cleanup"}))
	asked := leftBehind(t, broken, false, false, refused)
	out, code := disconnect(t)
	if code != 1 || *asked != 1 || !strings.Contains(out, "names don't resolve") || !strings.Contains(out, "only in a terminal") ||
		!strings.Contains(out, "masir daemon cleanup") || strings.Contains(out, "Disconnected") {
		t.Errorf("without a terminal: exit %d, asked %d times:\n%s", code, *asked, out)
	}
	asked = leftBehind(t, broken, true, false, errReported) // a wrong password
	if out, code = disconnect(t); code != 1 || *asked != 1 || !strings.Contains(out, "Couldn't remove it.") || strings.Contains(out, "Disconnected") {
		t.Errorf("refused: exit %d, asked %d times:\n%s", code, *asked, out)
	}
}

// disconnect doesn't start a stopped service, and what the service left is removed anyway.
func TestDisconnectCleansUpAfterAStoppedService(t *testing.T) {
	asked := leftBehind(t, leftover.Found{DNS: true}, true, true, nil)
	oldInstalled, oldAlive, oldEnsure := serviceIsInstalled, daemonAliveFn, daemonEnsure
	t.Cleanup(func() { serviceIsInstalled, daemonAliveFn, daemonEnsure = oldInstalled, oldAlive, oldEnsure })
	cachedClient = nil
	serviceIsInstalled = func() bool { return true }
	daemonAliveFn = func() bool { return false }
	daemonEnsure = func(bool) error { return errors.New("The service isn't running") }
	out, code := disconnect(t)
	if code != 0 || *asked != 1 || !strings.Contains(out, "The masir service is stopped, so masir is off.") {
		t.Errorf("exit %d, asked %d times:\n%s", code, *asked, out)
	}
	if out, code = disconnect(t); code != 1 || *asked != 1 || !strings.Contains(out, "The service isn't running") {
		t.Errorf("with nothing left: exit %d, asked %d times:\n%s", code, *asked, out)
	}
}

// A tunnel doesn't come up over what a killed daemon left, on trial or not, and nobody has to
// guess why names didn't resolve.
func TestConnectAfterAKilledDaemon(t *testing.T) {
	broken := leftover.Found{DNS: true, Routes: true}
	for name, c := range map[string]struct {
		argv     []string
		s        session
		repaired bool // by the daemon that connect started
		refused  bool // root isn't granted
		asked    int
		tun      bool
		code     int
		says     string
	}{
		"the new daemon repaired it":     {nil, session{}, true, false, 0, true, 0, "masir removed that."},
		"on trial too":                   {nil, session{remote: true, path: fakeReplies{ok: true}}, true, false, 0, true, 0, "masir removed that."},
		"a daemon that was there didn't": {nil, session{}, false, false, 1, true, 0, "Removed what the killed masir left."},
		"nobody can remove it":           {nil, session{remote: true, path: fakeReplies{ok: true}}, false, true, 1, false, 1, "Couldn't remove it"},
		"proxy mode says how":            {[]string{"--proxy"}, session{}, false, false, 0, false, 0, leftover.Fix},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupConnect(t, c.s)
			looked, asked := 0, 0
			oldFind, oldElevate := findLeftover, elevate
			t.Cleanup(func() { findLeftover, elevate = oldFind, oldElevate })
			findLeftover = func(context.Context) leftover.Found {
				if looked++; looked > 1 && (c.repaired || asked > 0 && !c.refused) {
					return leftover.Found{}
				}
				return broken
			}
			elevate = func(...string) error {
				asked++
				if c.refused {
					return errReported
				}
				return nil
			}
			out, code := connect(t, c.argv...)
			if code != c.code || asked != c.asked || f.st.TunRunning != c.tun || !strings.Contains(out, "names don't resolve") || !strings.Contains(out, c.says) {
				t.Errorf("exit %d, asked %d times, tunnel %v:\n%s", code, asked, f.st.TunRunning, out)
			}
		})
	}
}

func TestStatusNamesWhatAKilledDaemonLeft(t *testing.T) {
	leftBehind(t, leftover.Found{DNS: true}, true, true, nil)
	oldAlive, oldDial := daemonAliveFn, daemonDial
	t.Cleanup(func() { daemonAliveFn, daemonDial = oldAlive, oldDial })
	daemonDial = func() (pb.DaemonServiceClient, error) { return offDaemon{}, nil }
	for _, running := range []bool{false, true} {
		daemonAliveFn = func() bool { return running }
		out := printed(t, func() {
			if err := cmdStatus(args{flags: map[string][]string{"check": {"false"}}}); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, "names don't resolve") || !strings.Contains(out, "`masir disconnect`") {
			t.Errorf("daemon running: %v:\n%s", running, out)
		}
		out, _, _ = runJSONCommand(t, nil, "status", "--json", "--no-check")
		var v struct {
			Leftover struct {
				DNS     bool
				Problem string
			}
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || !v.Leftover.DNS || v.Leftover.Problem == "" {
			t.Errorf("daemon running: %v: %v:\n%s", running, err, out)
		}
	}
	findLeftover = func(context.Context) leftover.Found { return leftover.Found{} }
	daemonAliveFn = func() bool { return false }
	if out, _, _ := runJSONCommand(t, nil, "status", "--json"); out != `{"daemon":{"running":false}}`+"\n" {
		t.Errorf("with nothing left: %s", out)
	}
}

func TestCleanupAsRootDoesTheWorkItself(t *testing.T) {
	asked := leftBehind(t, leftover.Found{DNS: true}, true, true, nil)
	old := cleanupLeftover
	t.Cleanup(func() { cleanupLeftover = old })
	cleanupLeftover = func(context.Context) error {
		return errors.New("nothing was removed: a running masir has its tunnel up")
	}
	elevated = func() bool { return true }
	err := daemonCleanup(args{})
	if *asked != 0 || err == nil || !strings.Contains(message(err), "a running masir has its tunnel up") {
		t.Errorf("asked %d times: %v", *asked, err)
	}
}
