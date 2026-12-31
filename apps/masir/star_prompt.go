package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

var starInteractive = ui.Interactive

func starTerminal() bool {
	return appCtx.Err() == nil && elevatedResult == "" && os.Getenv("CI") == "" &&
		os.Getenv("TERM") != "dumb" && starInteractive()
}

// Only human output paths call this, once the whole action has succeeded.
// Recording an action must never change its exit status or start a daemon.
func starWin(verified bool) {
	if !starTerminal() {
		return
	}
	dir, err := paths.ConfigDir()
	if err == nil && invitation.CLIWin(dir, time.Now(), verified) {
		fmt.Print(starMessage())
	}
}

func starMessage() string {
	link := invitation.Repository
	if ui.Cyan(link) != link && os.Getenv("NO_COLOR") == "" {
		// OSC 8 makes the URL clickable. Keep it readable in other terminals.
		link = "\x1b]8;;" + link + "\x1b\\" + ui.Cyan(link) + "\x1b]8;;\x1b\\"
	}
	return "\n" + ui.Yellow("★") + "  Thanks for using Masir!\n" +
		"   Star on GitHub ↗  " + link + "\n"
}

// Avoid asking alongside a warning, while disconnected or during a partial
// success. A status report can establish the same healthy connection as connect.
func healthyForStar(st *pb.Status) bool {
	if st == nil {
		return false
	}
	return st.GetXrayRunning() && st.GetSettings().GetPower() && st.GetActiveConfigId() != "" &&
		!st.GetActiveStale() && st.GetLastError() == "" && st.GetFellBackRules() == 0 && len(st.GetRuleProblems()) == 0 &&
		(!st.GetSettings().GetTun() || st.GetTunRunning())
}

func verifiedForStar(st *pb.Status, c *connectivity) bool {
	return healthyForStar(st) && c != nil && c.Internet.OK && c.Proxy.OK && (c.Exit == nil || c.Exit.OK) && c.SubscriptionIssue == ""
}

func usableSubscription(sub *pb.Subscription) bool {
	return sub.GetConfigCount() > 0 && sub.LastError == "" && subscriptionProblem(sub) == ""
}

// The edit response has no status. Only consult the already-connected daemon,
// with a short deadline and no interactive recovery or connectivity probes.
func starAfterRuleEdit() {
	if cachedClient == nil || !starTerminal() {
		return
	}
	ctx, cancel := context.WithTimeout(appCtx, 150*time.Millisecond)
	defer cancel()
	res, err := cachedClient.GetStatus(ctx, &pb.GetStatusRequest{})
	if err == nil && healthyForStar(res.GetStatus()) && res.Status.Settings.GetRulesEnabled() {
		starWin(false)
	}
}

// A subscription refresh can succeed before the daemon is connected or while
// the active config became stale (ActiveStale). Always accumulate usable wins,
// but only claim an invitation when the daemon's current status is healthy.
func starAfterSubRefresh() {
	if !starTerminal() {
		return
	}
	healthy := false
	if cachedClient != nil {
		ctx, cancel := context.WithTimeout(appCtx, 150*time.Millisecond)
		defer cancel()
		if res, err := cachedClient.GetStatus(ctx, &pb.GetStatusRequest{}); err == nil {
			healthy = healthyForStar(res.GetStatus())
		}
	}
	if healthy {
		starWin(false)
		return
	}
	if dir, err := paths.ConfigDir(); err == nil {
		invitation.CLIRecordWin(dir, false)
	}
}
