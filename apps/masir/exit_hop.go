package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const exitHopKey = "exitHop"

// exitHop is the setting in the command line's words; "" from a daemon that has none.
func exitHop(s *pb.Settings) string {
	switch s.GetExitHop() {
	case pb.ExitHop_EXIT_HOP_NONE:
		return "none"
	case pb.ExitHop_EXIT_HOP_WARP:
		return "warp"
	}
	return ""
}

func validateExitHop(v string) error {
	if v != "none" && v != "warp" {
		return fail("exit hop is none or warp")
	}
	return nil
}

func errNoExitHop() error {
	return &userError{headline: "The running masir daemon has no exit hop yet.", advice: staleDaemonAdvice()}
}

// setExitHop changes the hop. The first time, that includes registering a device, which
// takes a while.
func setExitHop(v string) error {
	before, err := currentStatus()
	if err != nil {
		return err
	}
	if exitHop(before.GetSettings()) == "" {
		return errNoExitHop()
	}
	hop := pb.ExitHop_EXIT_HOP_NONE
	label := "Turning the exit hop off"
	if v == "warp" {
		hop, label = pb.ExitHop_EXIT_HOP_WARP, "Turning WARP on"
		if !before.GetExitHop().GetHasDevice() {
			label = "Registering a WARP device through your server"
		}
	}
	sp := ui.Spin(label)
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.UpdateSettingsResponse, error) {
		return c.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ExitHop: &hop})
	}); err != nil {
		failWith(sp, "", err)
		return errReported
	}
	st, err := currentStatus()
	if err != nil {
		failWith(sp, "", err)
		return errReported
	}
	if hop == pb.ExitHop_EXIT_HOP_NONE {
		sp.Stop(fmt.Sprintf("Exit hop set to none (%s).", appliedNote(st)))
		return nil
	}
	return reportExit(sp, st, "Exit hop set to WARP")
}

// cmdExitDevice replaces the WARP device.
func cmdExitDevice(args) error {
	st, err := currentStatus()
	if err != nil {
		return err
	}
	if exitHop(st.GetSettings()) == "" {
		return errNoExitHop()
	}
	sp := ui.Spin("Registering a WARP device through your server")
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.RenewExitDeviceResponse, error) {
		return c.RenewExitDevice(ctx, &pb.RenewExitDeviceRequest{})
	}); err != nil {
		failWith(sp, "", err)
		return errReported
	}
	if st, err = currentStatus(); err != nil {
		failWith(sp, "", err)
		return errReported
	}
	if exitHop(st.GetSettings()) == "none" {
		sp.Stop("New WARP device registered. The exit hop is off.")
		return nil
	}
	return reportExit(sp, st, "New WARP device registered")
}

// reportExit ends sp with whether the hop works, which only a request through it can tell.
func reportExit(sp *ui.Spinner, st *pb.Status, done string) error {
	if !st.GetXrayRunning() {
		sp.Stop(done + " (takes effect when you connect).")
		return nil
	}
	exit := waitExit(func() (*pb.Status, error) { return currentStatus() }, st).GetExitHop()
	switch exit.GetState() {
	case pb.ExitHopState_EXIT_HOP_STATE_UP:
		sp.Stop(done + ". " + ui.Dim("Sites see "+exitAddress(exit)+"."))
		if exit.GetTransport() == pb.ExitTransport_EXIT_TRANSPORT_HTTP2 {
			ui.Info("WARP is reached " + exitTransport(exit) + ".")
		}
	case pb.ExitHopState_EXIT_HOP_STATE_CHECKING, pb.ExitHopState_EXIT_HOP_STATE_IDLE:
		sp.Stop(done + ". `masir status` shows whether it works.")
	default:
		sp.Stop(done + ".")
		ui.Warn(exitProblem(exit) + " Proxied traffic is blocked until it does.")
	}
	if n := exit.GetOtherExitRules(); n > 0 {
		ui.Info(otherExitText(n))
	}
	return appCtx.Err() // quitting ended the wait, not the change
}

// exitCheckWait is a little more than the daemon's own check can take. A variable so the
// tests need not wait.
var exitCheckWait, exitCheckEvery = 35 * time.Second, 250 * time.Millisecond

// waitExit returns the first status in which the hop has been checked, or the last one.
func waitExit(ask func() (*pb.Status, error), st *pb.Status) *pb.Status {
	deadline := time.Now().Add(exitCheckWait)
	for st.GetExitHop().GetState() == pb.ExitHopState_EXIT_HOP_STATE_CHECKING && time.Now().Before(deadline) {
		select {
		case <-appCtx.Done():
			return st
		case <-time.After(exitCheckEvery):
		}
		next, err := ask()
		if err != nil {
			return st
		}
		st = next
	}
	return st
}

// exitDown reports a hop that lets nothing out.
func exitDown(exit *pb.ExitHopStatus) bool {
	switch exit.GetState() {
	case pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN, pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN, pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE:
		return true
	}
	return false
}

func exitProblem(exit *pb.ExitHopStatus) string {
	text := failure.ExitHop(exit.GetError())
	if exit.GetState() == pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE || strings.Contains(text, "new WARP device") {
		text += " `masir settings new-warp-device` registers one."
	}
	return text
}

// exitTransport is how the hop reaches WARP; "" from a daemon that doesn't say.
func exitTransport(exit *pb.ExitHopStatus) string {
	switch exit.GetTransport() {
	case pb.ExitTransport_EXIT_TRANSPORT_HTTP3:
		return "over HTTP/3"
	case pb.ExitTransport_EXIT_TRANSPORT_HTTP2:
		return "over HTTP/2, which can be slower. This server doesn't carry the UDP that HTTP/3 needs"
	}
	return ""
}

func exitAddress(exit *pb.ExitHopStatus) string {
	name := countryNames[strings.ToLower(exit.GetCountry())]
	if name == "" {
		return exit.GetIp()
	}
	return exit.GetIp() + " in " + name
}

func otherExitText(n uint32) string {
	if n == 1 {
		return "1 rule names another server. Its traffic leaves from there, not through WARP."
	}
	return fmt.Sprintf("%d rules name another server. Their traffic leaves from there, not through WARP.", n)
}

// exitRows are the status lines about the hop. It is only there when it is on, or when it
// couldn't be turned on.
func exitRows(st *pb.Status) [][2]string {
	exit := st.GetExitHop()
	if exitHop(st.GetSettings()) != "warp" {
		if exit.GetError() == "" {
			return nil
		}
		return [][2]string{{"Exit Hop", ui.Gray("none") + ui.Dim(" — last try failed: ") + ui.Yellow(failure.ExitHop(exit.GetError()))}}
	}
	server := st.GetActiveConfigName()
	if server == "" {
		server = "your server"
	}
	rows := [][2]string{{"Proxy Path", ui.Cyan(server) + ui.Dim(" → ") + ui.Cyan("WARP") + ui.Dim(" → ") + "internet"}}
	state := ""
	switch exit.GetState() {
	case pb.ExitHopState_EXIT_HOP_STATE_UP:
		state = ui.Green("up") + ui.Dim(" (sites see "+exitAddress(exit)+")")
	case pb.ExitHopState_EXIT_HOP_STATE_CHECKING:
		state = ui.Yellow("checking")
	case pb.ExitHopState_EXIT_HOP_STATE_REGISTERING:
		state = ui.Yellow("registering a device")
	case pb.ExitHopState_EXIT_HOP_STATE_IDLE:
		state = ui.Dim("used once you connect")
	default:
		state = ui.Red("down, so proxied traffic is blocked. " + exitProblem(exit))
	}
	rows = append(rows, [2]string{"Exit Hop", state})
	if way := exitTransport(exit); way != "" && exit.GetState() == pb.ExitHopState_EXIT_HOP_STATE_UP {
		rows = append(rows, [2]string{"WARP Link", ui.Dim(way)})
	}
	if n := exit.GetOtherExitRules(); n > 0 {
		rows = append(rows, [2]string{"Rules", ui.Yellow(otherExitText(n))})
	}
	return rows
}

// exitChecked reports whether a running hop is there to be checked.
func exitChecked(st *pb.Status) bool {
	return exitHop(st.GetSettings()) == "warp" && st.GetXrayRunning() && st.GetActiveConfigId() != ""
}

// probeExit is the daemon's own check of the hop. Only the daemon can make it: a rule could
// send a request from here another way.
func probeExit(c pb.DaemonServiceClient, st *pb.Status) probeResult {
	ask := func() (*pb.Status, error) {
		ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
		defer cancel()
		res, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
		return res.GetStatus(), err
	}
	exit := waitExit(ask, st).GetExitHop()
	switch {
	case exit.GetState() == pb.ExitHopState_EXIT_HOP_STATE_UP:
		return probeResult{OK: true}
	case exitDown(exit):
		return probeResult{Error: exitProblem(exit)}
	}
	return probeResult{Skipped: "not checked yet"}
}
