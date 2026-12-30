package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// exitDaemon has a server selected. Turning the hop on takes one status to be checked.
type exitDaemon struct {
	pb.DaemonServiceClient
	st      *pb.Status
	after   *pb.ExitHopStatus // what the check finds
	refuse  error
	renewed int
	setTo   []pb.ExitHop
}

func newExitDaemon(hop pb.ExitHop, after *pb.ExitHopStatus) *exitDaemon {
	return &exitDaemon{after: after, st: &pb.Status{
		XrayRunning: true, ProxyRunning: true, ActiveConfigId: "one", ActiveConfigName: "Berlin",
		Settings: &pb.Settings{ExitHop: hop, Power: true}, ExitHop: &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_OFF},
	}}
}

func (f *exitDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	st := proto.Clone(f.st).(*pb.Status)
	if f.st.ExitHop.GetState() == pb.ExitHopState_EXIT_HOP_STATE_CHECKING {
		f.st.ExitHop = f.after
	}
	return &pb.GetStatusResponse{Status: st}, nil
}

func (f *exitDaemon) GetSettings(context.Context, *pb.GetSettingsRequest, ...grpc.CallOption) (*pb.GetSettingsResponse, error) {
	return &pb.GetSettingsResponse{Settings: f.st.Settings, Defaults: &pb.Settings{ExitHop: pb.ExitHop_EXIT_HOP_NONE}}, nil
}

func (f *exitDaemon) UpdateSettings(_ context.Context, req *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	if f.refuse != nil {
		return nil, f.refuse
	}
	f.setTo = append(f.setTo, req.GetExitHop())
	f.st.Settings.ExitHop = req.GetExitHop()
	f.st.ExitHop = &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_OFF}
	if req.GetExitHop() == pb.ExitHop_EXIT_HOP_WARP {
		f.st.ExitHop.State = pb.ExitHopState_EXIT_HOP_STATE_CHECKING
	}
	return &pb.UpdateSettingsResponse{Settings: f.st.Settings}, nil
}

func (f *exitDaemon) RenewExitDevice(context.Context, *pb.RenewExitDeviceRequest, ...grpc.CallOption) (*pb.RenewExitDeviceResponse, error) {
	if f.refuse != nil {
		return nil, f.refuse
	}
	f.renewed++
	return &pb.RenewExitDeviceResponse{}, nil
}

func (f *exitDaemon) run(t *testing.T, argv ...string) (string, int) {
	t.Helper()
	oldClient, oldExit, oldErr, oldEvery := cachedClient, exitStatus, lastErr, exitCheckEvery
	cachedClient, exitStatus, exitCheckEvery = f, 0, time.Millisecond
	defer func() { cachedClient, exitStatus, lastErr, exitCheckEvery = oldClient, oldExit, oldErr, oldEvery }()
	out, err := captureCommandOutput(t, func() error { return executeCLI(context.Background(), argv) })
	if err != nil {
		exitStatus = 1
	}
	return ui.StripANSI(out), exitStatus
}

func upHop() *pb.ExitHopStatus {
	return &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_UP, HasDevice: true, Ip: "198.51.100.7", Country: "NL",
		Transport: pb.ExitTransport_EXIT_TRANSPORT_HTTP3}
}

func downHop() *pb.ExitHopStatus {
	return &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, HasDevice: true, OtherExitRules: 2,
		Error: "the server answers, but WARP behind it doesn't"}
}

func wantText(t *testing.T, out string, words ...string) {
	t.Helper()
	for _, w := range words {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
}

func TestSettingsSetExitHop(t *testing.T) {
	f := newExitDaemon(pb.ExitHop_EXIT_HOP_NONE, upHop())
	out, code := f.run(t, "settings", "set", "exitHop", "WARP")
	if code != 0 || len(f.setTo) != 1 || f.setTo[0] != pb.ExitHop_EXIT_HOP_WARP {
		t.Fatalf("exit %d, set %v:\n%s", code, f.setTo, out)
	}
	wantText(t, out, "Exit hop set to WARP", "198.51.100.7 in Netherlands")
	if strings.Contains(out, "HTTP/") {
		t.Errorf("the usual way to WARP needs no words:\n%s", out)
	}

	if out, code = f.run(t, "settings", "get", "exit-hop"); code != 0 || strings.TrimSpace(out) != "warp" {
		t.Fatalf("get: exit %d, %q", code, out)
	}
	out, _ = f.run(t, "settings", "list", "--json")
	var list map[string]any
	if err := json.Unmarshal([]byte(out), &list); err != nil || list["exitHop"] != "warp" {
		t.Fatalf("list: %v, %v", list["exitHop"], err)
	}
	if out, code = f.run(t, "settings", "reset", "exitHop"); code != 0 || f.setTo[1] != pb.ExitHop_EXIT_HOP_NONE {
		t.Fatalf("reset: exit %d, set %v:\n%s", code, f.setTo, out)
	}
	if out, code = f.run(t, "settings", "set", "exitHop", "tor"); code == 0 || len(f.setTo) != 2 {
		t.Fatalf("an unknown hop: exit %d:\n%s", code, out)
	}
}

// A hop that doesn't work lets the setting be saved and nothing out. The person hears both.
func TestSettingsSetExitHopThatDoesntWork(t *testing.T) {
	f := newExitDaemon(pb.ExitHop_EXIT_HOP_NONE, downHop())
	out, _ := f.run(t, "settings", "set", "exitHop", "on")
	wantText(t, out, "Your server works, but WARP doesn't answer behind it", "`masir settings new-warp-device`", "Proxied traffic is blocked", "2 rules name another server")

	f = newExitDaemon(pb.ExitHop_EXIT_HOP_NONE, nil)
	f.refuse = status.Error(codes.FailedPrecondition, "turn masir on first: a WARP device is registered through your server, never directly")
	out, code := f.run(t, "settings", "set", "exitHop", "warp")
	if code == 0 {
		t.Fatal("a refusal passed for success")
	}
	wantText(t, out, "Connect first.")

	f.refuse = status.Error(codes.Unavailable, "register with WARP: Cloudflare refused with status 403")
	out, _ = f.run(t, "settings", "set", "exitHop", "warp")
	wantText(t, out, "Cloudflare refused to register")
	if strings.Contains(out, "subscription") {
		t.Errorf("blames the subscription:\n%s", out)
	}
}

func TestSettingsSetExitHopOverTheSlowerWay(t *testing.T) {
	hop := upHop()
	hop.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP2
	out, code := newExitDaemon(pb.ExitHop_EXIT_HOP_NONE, hop).run(t, "settings", "set", "exitHop", "warp")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantText(t, out, "Exit hop set to WARP", "over HTTP/2, which can be slower")
}

func TestExitHopWithAnOldDaemon(t *testing.T) {
	f := newExitDaemon(pb.ExitHop_EXIT_HOP_UNSPECIFIED, nil)
	f.st.ExitHop = nil
	for _, argv := range [][]string{{"settings", "set", "exitHop", "warp"}, {"settings", "get", "exitHop"}, {"settings", "new-warp-device"}} {
		out, code := f.run(t, argv...)
		if code == 0 || len(f.setTo) != 0 || f.renewed != 0 {
			t.Fatalf("%v: exit %d", argv, code)
		}
		wantText(t, out, "has no exit hop yet")
	}
	for _, argv := range [][]string{{"settings", "list"}, {"settings", "list", "--json"}, {"status", "--check=false"}} {
		if out, code := f.run(t, argv...); code != 0 || strings.Contains(strings.ToLower(out), "exit") {
			t.Errorf("%v offers it: exit %d\n%s", argv, code, out)
		}
	}
}

// The setting is saved by the time the hop is checked. Quitting then ends only the wait, and
// the command still ends as every other one that was quit.
func TestQuitWhileTheExitHopIsChecked(t *testing.T) {
	for _, argv := range [][]string{{"settings", "set", "exitHop", "warp"}, {"settings", "new-warp-device"}} {
		f := newExitDaemon(pb.ExitHop_EXIT_HOP_WARP, &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_CHECKING})
		f.st.ExitHop = f.after
		oldCtx, oldClient, oldExit, oldErr := appCtx, cachedClient, exitStatus, lastErr
		ctx, quit := context.WithCancel(context.Background())
		appCtx, cachedClient, exitStatus = ctx, f, 0
		time.AfterFunc(300*time.Millisecond, quit)
		out, _ := captureCommandOutput(t, func() error { return executeCLI(ctx, argv) })
		code := exitStatus
		appCtx, cachedClient, exitStatus, lastErr = oldCtx, oldClient, oldExit, oldErr
		if code != 130 {
			t.Errorf("%v: exit %d, want 130:\n%s", argv, code, ui.StripANSI(out))
		}
		wantText(t, ui.StripANSI(out), "`masir status` shows whether it works")
	}
}

func TestNewWarpDevice(t *testing.T) {
	f := newExitDaemon(pb.ExitHop_EXIT_HOP_WARP, nil)
	f.st.ExitHop = upHop()
	out, code := f.run(t, "settings", "new-warp-device")
	if code != 0 || f.renewed != 1 {
		t.Fatalf("exit %d, renewed %d:\n%s", code, f.renewed, out)
	}
	wantText(t, out, "New WARP device registered")
}

func TestStatusShowsThePathAndTheExit(t *testing.T) {
	f := newExitDaemon(pb.ExitHop_EXIT_HOP_WARP, nil)
	f.st.ExitHop = upHop()
	out, _ := f.run(t, "status", "--check=false")
	wantText(t, out, "Berlin → WARP → internet", "sites see 198.51.100.7 in Netherlands", "over HTTP/3")

	f.st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP2
	out, _ = f.run(t, "status", "--check=false")
	wantText(t, out, "over HTTP/2, which can be slower")
	if strings.Contains(out, "UDP") {
		t.Errorf("says more about the server than the daemon knows:\n%s", out)
	}
	f.st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_UNSPECIFIED
	if out, _ = f.run(t, "status", "--check=false"); strings.Contains(out, "WARP Link") {
		t.Errorf("a daemon that doesn't say how is spoken for:\n%s", out)
	}

	f.st.ExitHop = downHop()
	out, _ = f.run(t, "status", "--check=false")
	wantText(t, out, "Berlin → WARP → internet", "down, so proxied traffic is blocked", "Try another server", "2 rules name another server")

	out, _ = f.run(t, "status", "--check=false", "--json")
	var js struct {
		Status struct {
			ExitHop struct{ State, Transport string }
		}
	}
	if err := json.Unmarshal([]byte(out), &js); err != nil || js.Status.ExitHop.State != "EXIT_HOP_STATE_EXIT_DOWN" {
		t.Fatalf("json: %+v, %v", js, err)
	}

	f = newExitDaemon(pb.ExitHop_EXIT_HOP_NONE, nil)
	out, _ = f.run(t, "status", "--check=false")
	if strings.Contains(out, "WARP") || strings.Contains(out, "Exit Hop") {
		t.Fatalf("a hop that is off takes up room:\n%s", out)
	}
	f.st.ExitHop.Error = "register with WARP: Cloudflare refused with status 403"
	out, _ = f.run(t, "status", "--check=false")
	wantText(t, out, "last try failed", "Cloudflare refused to register")
}

func TestVerdictKnowsTheExit(t *testing.T) {
	c := &connectivity{Internet: probeResult{OK: true}, Proxy: probeResult{OK: true}, Exit: &probeResult{Error: "x"}}
	out, _ := captureCommandOutput(t, func() error { c.verdict(); return nil })
	wantText(t, out, "WARP behind it doesn't")
	if f := newExitDaemon(pb.ExitHop_EXIT_HOP_WARP, nil); verifiedForStar(f.st, c) {
		t.Error("a blocked connection counts as a working one")
	}
}

func TestExitHopCompletion(t *testing.T) {
	out, _ := completeSetting(nil, []string{"exitHop"}, "")
	if len(out) != 2 || !strings.HasPrefix(out[0], "none\t") || !strings.HasPrefix(out[1], "warp\t") {
		t.Fatalf("values: %q", out)
	}
	keys, _ := completeSettingKeys(nil, nil, "")
	if !strings.Contains(strings.Join(keys, "\n"), "exitHop\t") {
		t.Fatalf("keys: %q", keys)
	}
}

// The version that a rollback puts back can be from before the exit hop. It reads the same
// settings, says nothing about that one and sends traffic out from the server.
func TestRollbackToAVersionWithoutTheExitHop(t *testing.T) {
	old := serviceStatusFn
	t.Cleanup(func() { serviceStatusFn = old })
	for name, tc := range map[string]struct {
		hop   pb.ExitHop
		err   error
		warns bool
	}{
		"without": {warns: true},
		"with":    {hop: pb.ExitHop_EXIT_HOP_WARP},
		"off":     {hop: pb.ExitHop_EXIT_HOP_NONE},
		"silent":  {err: errors.New("no answer")},
	} {
		serviceStatusFn = func() (*pb.Status, error) {
			return &pb.Status{Settings: &pb.Settings{ExitHop: tc.hop}}, tc.err
		}
		out, _ := captureCommandOutput(t, func() error { rolledBack(); return nil })
		if got := strings.Contains(out, "no exit hop"); got != tc.warns || !strings.Contains(out, "previous masir version is running") {
			t.Errorf("%s: warns %v, want %v:\n%s", name, got, tc.warns, out)
		}
	}
}

func TestLatencyOfAServerThatWasNotTested(t *testing.T) {
	got := ui.StripANSI(latencyText(&pb.LatencyResult{Error: failure.NotTested + ": this config has no proxy server in it, and the exit hop is on"}))
	if !strings.Contains(got, "not tested") || !strings.Contains(got, "exit hop is on") {
		t.Errorf("shows %q", got)
	}
}
