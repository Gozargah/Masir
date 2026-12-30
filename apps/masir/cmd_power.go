package main

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/doctor"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdConnect turns masir on: TUN unless --proxy. It gets root first
// (TUN needs it), then turns everything on behind one spinner and says exactly what
// runs, so a TUN failure never hides behind an earlier "masir is on".
func cmdConnect(a args) error {
	tun := a.boolean("tun", true) && !a.boolean("proxy", false)
	if tun {
		if err := ensurePrivileged(tunNeedsPrivilege); err != nil {
			return err
		}
	}
	sp := ui.Spin("Connecting")
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetPowerResponse, error) {
		return c.SetPower(ctx, &pb.SetPowerRequest{On: true})
	}); err != nil {
		if cancelled(err) { // at the question about rules that can't run
			return err
		}
		failWith(sp, "Couldn't turn masir on: ", err)
		return errReported
	}
	_, tunErr := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetTunEnabledResponse, error) {
		return c.SetTunEnabled(ctx, &pb.SetTunEnabledRequest{Enabled: tun})
	})
	st, err := currentStatus()
	if err != nil {
		failWith(sp, "", err)
		return errReported
	}
	switch {
	case tunErr != nil && cancelled(tunErr):
		sp.Fail("Cancelled.")
		return tunErr
	case tunErr != nil:
		failWith(sp, "Couldn't change tunnel mode. ", tunErr)
		if st.ProxyRunning {
			ui.Warn(fmt.Sprintf("masir is on in proxy mode only: apps set to use %s go through it.", st.ProxyAddress))
		}
	case st.TunRunning:
		sp.Stop(fmt.Sprintf("Connected in TUN mode %s", ui.Dim("· proxy on "+st.ProxyAddress)))
	default:
		sp.Stop(fmt.Sprintf("Connected in proxy mode %s", ui.Dim("· proxy on "+st.ProxyAddress)))
	}

	if st.TunRunning {
		warnTunnelRoutes(st)
	}
	switch {
	case st.ActiveConfigId == "":
		ui.Warn("No proxy selected yet, so everything goes direct. Pick one with `masir use`.")
	case st.Settings.GetFallback() == pb.Fallback_FALLBACK_DIRECT:
		ui.Info("Unmatched traffic goes direct. Send it through the proxy with `masir mode proxy`.")
	}
	var conn *connectivity
	if c, err := daemon(); err == nil {
		conn = showConnectivity(c, st)
		fmt.Println()
	}
	if tunErr != nil {
		return errReported
	}
	if verifiedForStar(st, conn) {
		starWin(true)
	}
	return appCtx.Err()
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
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetPowerResponse, error) {
		return c.SetPower(ctx, &pb.SetPowerRequest{On: false})
	})
	// Also without an answer: what a killed service left stays until somebody starts it.
	if left := findLeftover(appCtx); left.Any() && !cancelled(err) {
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
