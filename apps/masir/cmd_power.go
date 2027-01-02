package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdConnect turns masir on: TUN unless --proxy. It gets root first
// (TUN needs it), then turns everything on behind one spinner and says exactly what
// runs, so a TUN failure never hides behind an earlier "masir is on". In a remote session
// the tunnel is on trial first (see connectTrial).
func cmdConnect(a args) error {
	tun := a.boolean("tun", true) && !a.boolean("proxy", false)
	left := findLeftover(appCtx)
	if left.Any() {
		ui.Warn(left.Problem())
	}
	var trial *connectTrial
	if tun {
		var err error
		if trial, err = newConnectTrial(a, "masir connect", "masir connect --proxy"); err != nil {
			return err
		}
		if err := ensurePrivilegedFor(tunNeedsPrivilege, trial != nil); err != nil {
			return err
		}
	}
	if left.Any() {
		if err := repairedBeforeConnect(tun); err != nil {
			return err
		}
	}
	if trial != nil {
		return connectOnTrial(a, trial)
	}
	defer oneWait()() // two calls, and one wait for the person
	sp := ui.Spin("Connecting")
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetPowerResponse, error) {
		return c.SetPower(ctx, &pb.SetPowerRequest{On: true})
	}); err != nil {
		return connectFailed(sp, err)
	}
	_, tunErr := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetTunEnabledResponse, error) {
		return c.SetTunEnabled(ctx, &pb.SetTunEnabledRequest{Enabled: tun})
	})
	if tunErr != nil && cancelled(tunErr) {
		sp.Fail("Cancelled.")
		return tunErr
	}
	st, err := currentStatus()
	if err != nil {
		failWith(sp, "", err)
		return errReported
	}
	switch {
	case tunErr != nil:
		failWith(sp, "Couldn't change tunnel mode. ", tunErr)
		if st.ProxyRunning {
			ui.Warn(fmt.Sprintf("masir is on in proxy mode only: apps set to use %s go through it.", st.ProxyAddress))
		}
	default:
		sayConnected(sp, st)
	}
	sayRouting(st)
	if tunErr != nil {
		if a.boolean("check", true) {
			connectionOf(st)
		}
		return errReported
	}
	return checkConnection(a, st)
}

// connectOnTrial connects from a remote session: the tunnel has to prove itself, and isn't
// saved until it has.
func connectOnTrial(a args, trial *connectTrial) error {
	if st, err := currentStatus(); err != nil {
		return err
	} else if !st.TunRunning || st.TunTrialEndsAtMs != 0 {
		trial.announce()
	}
	sp := ui.Spin("Connecting")
	if err := trial.start(); err != nil {
		return connectFailed(sp, err)
	}
	st, err := currentStatus()
	if err != nil {
		failWith(sp, "", err)
		if trial.id == "" {
			return errReported
		}
		return trial.back("masir couldn't tell what runs, so it turned the tunnel off again.", advice{})
	}
	sayConnected(sp, st)
	if st.TunTrialEndsAtMs != 0 {
		trial.ends = time.UnixMilli(st.TunTrialEndsAtMs)
	}
	if trial.id == "" { // the session came through this tunnel
		sayRouting(st)
		return checkConnection(a, st)
	}
	if trial.attended() { // the question first: its time is running
		if err := trial.settle(nil); err != nil {
			return err
		}
		sayRouting(st)
		return checkConnection(a, st)
	}
	var check func() *connectivity
	if a.boolean("check", true) {
		check = func() *connectivity { return connectionOf(st) }
	}
	sayRouting(st)
	return trial.settle(check)
}

// connectFailed reports that masir couldn't be turned on. A person who quit at the question
// about rules that can't run gets no failure.
func connectFailed(sp *ui.Spinner, err error) error {
	if cancelled(err) {
		return err
	}
	failWith(sp, "Couldn't turn masir on: ", err)
	return errReported
}

func sayConnected(sp *ui.Spinner, st *pb.Status) {
	mode := "proxy"
	if st.TunRunning {
		mode = "TUN"
	}
	sp.Stop(fmt.Sprintf("Connected in %s mode %s", mode, ui.Dim("· proxy on "+st.ProxyAddress)))
}

func sayRouting(st *pb.Status) {
	if st.TunRunning {
		warnTunnelRoutes(st)
	}
	switch {
	case st.ActiveConfigId == "":
		ui.Warn("No proxy selected yet, so everything goes direct. Pick one with `masir use`.")
	case st.Settings.GetFallback() == pb.Fallback_FALLBACK_DIRECT:
		ui.Info("Unmatched traffic goes direct. Send it through the proxy with `masir mode proxy`.")
	}
}

// connectionOf tests the connection and shows the result; nil when the daemon is gone.
func connectionOf(st *pb.Status) *connectivity {
	c, err := daemon()
	if err != nil {
		return nil
	}
	return connectionThrough(c, st)
}

// connectionThrough is connectionOf for a daemon that isn't necessarily the caller's own.
func connectionThrough(c pb.DaemonServiceClient, st *pb.Status) *connectivity {
	conn := showConnectivity(c, st)
	fmt.Println()
	return conn
}

// checkConnection tests the connection of a masir that is on, unless --no-check. One that
// doesn't work is a failure with its own exit code, and masir stays on: connecting before
// the network is up is fine, and so is changing the server next.
func checkConnection(a args, st *pb.Status) error {
	if !a.boolean("check", true) {
		return appCtx.Err()
	}
	conn := connectionOf(st)
	if err := appCtx.Err(); err != nil {
		return err
	}
	if conn.failed() {
		left := "masir stays on: the proxy on " + st.ProxyAddress + " is up."
		if st.TunRunning {
			left = "masir stays on: the tunnel is up, and this system's traffic goes into it."
		}
		adv := conn.advice()
		adv.text = strings.TrimSuffix(adv.text, ":") + ", or turn masir off:"
		adv.cmds = append(adv.cmds, "masir disconnect")
		return coded(exitNoConnectivity, &userError{headline: "Connected, but the connection doesn't work.", details: left, advice: adv})
	}
	if verifiedForStar(st, conn) {
		starWin(true)
	}
	return nil
}

// warnTunnelRoutes says so when the tunnel is up but the machine's traffic goes past it,
// or when it can cut off connections to this machine.
func warnTunnelRoutes(st *pb.Status) {
	env := doctor.Env{TunRunning: true, TunGateway: st.Settings.GetTunGateway()}
	for _, r := range doctor.RunChecks(appCtx, doctor.TunnelRoutes(), env, nil) {
		if r.State == doctor.Warn {
			ui.Warn(r.Detail + " " + r.Fix)
		}
	}
}

func cmdDisconnect(args) error {
	before := findLeftover(appCtx)
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetPowerResponse, error) {
		return c.SetPower(ctx, &pb.SetPowerRequest{On: false})
	})
	// Also without an answer: what a killed service left stays until somebody starts it.
	left := findLeftover(appCtx)
	if before.Any() && !left.Any() { // a daemon with the rights started for this, and did it
		ui.Warn(before.Problem())
		ui.Info(removedLeftover(before))
	}
	if left.Any() && !cancelled(err) {
		if cerr := removeLeftover(left); cerr != nil {
			return cerr
		}
		if err != nil && serviceIsInstalled() && !daemonAliveFn() {
			ui.Info("The masir service is stopped, so masir is off. `masir daemon start` starts it.")
			return nil
		}
	}
	if err != nil {
		return err
	}
	st, err := currentStatus()
	if err != nil {
		return err
	}
	if st.ProxyRunning {
		ui.Success(fmt.Sprintf("Disconnected. TUN is off; the proxy on %s stays up (always-on proxy).", st.ProxyAddress))
	} else {
		ui.Success("Disconnected. The daemon keeps running; `masir connect` turns it back on.")
	}
	return nil
}

func cmdMode(a args) error {
	st, err := currentStatus()
	if err != nil {
		return err
	}
	current := "direct"
	if st.Settings.GetFallback() == pb.Fallback_FALLBACK_PROXY {
		current = "proxy"
	}
	mode := a.arg(0)
	if a.boolean("json", false) {
		if mode != "" {
			return fail("--json prints the current mode; it can't be used to set one")
		}
		fmt.Printf("{\"mode\":%q}\n", current)
		return nil
	}
	if mode == "" {
		if !ui.Interactive() {
			fmt.Println(current)
			return nil
		}
		mode, err = ui.Select("Default routing mode (catch-all at the end of rules)", []ui.Option[string]{
			{Label: "Proxy", Hint: "route unmatched traffic through the active proxy", Value: "proxy"},
			{Label: "Direct", Hint: "send unmatched traffic directly without proxy", Value: "direct"},
		}, current)
		if err != nil {
			return err
		}
	}
	if mode != "proxy" && mode != "direct" {
		return fail("mode must be proxy or direct")
	}
	if err := setFallback(mode); err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Routing mode set to %s (%s).", mode, appliedNote(st)))
	return nil
}

// setFallback sends unmatched traffic to the proxy or direct. The proxy needs a server, so
// with none selected it offers to pick one first.
func setFallback(mode string) error {
	f := pb.Fallback_FALLBACK_DIRECT
	if mode == "proxy" {
		f = pb.Fallback_FALLBACK_PROXY
	}
	set := func() error {
		_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetFallbackResponse, error) {
			return c.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: f})
		})
		return err
	}
	err := set()
	if status.Code(err) == codes.FailedPrecondition && ui.Interactive() && activeKey() == "" {
		ui.Info("No server is selected yet. Pick one first.")
		if err := cmdUse(args{flags: map[string][]string{}}); err != nil {
			return err
		}
		err = set()
	}
	if status.Code(err) == codes.FailedPrecondition {
		msg, _ := describe(err)
		return advised(sentence(msg), "Pick one with:", "masir use")
	}
	return err
}

func currentStatus() (*pb.Status, error) {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetStatusResponse, error) {
		return c.GetStatus(ctx, &pb.GetStatusRequest{})
	})
	if err != nil {
		return nil, err
	}
	return res.Status, nil
}

// appliedNote says whether a change already took effect.
func appliedNote(st *pb.Status) string {
	if st.XrayRunning {
		return "applied"
	}
	return "takes effect when you connect"
}
