package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const probeURL = "https://www.gstatic.com/generate_204"

// directProbeConfig is a bare Xray config whose only outbound is freedom, used to
// measure the network as it is without any of masir's routing.
const directProbeConfig = `{"outbounds":[{"tag":"direct","protocol":"freedom"}]}`

func cmdStatus(a args) error {
	c, ok := runningDaemon()
	if !ok {
		left := findLeftover(appCtx)
		if a.boolean("json", false) {
			out := map[string]any{"daemon": map[string]any{"running": false}}
			addLeftover(out, left)
			b, _ := json.Marshal(out)
			fmt.Println(string(b))
			return nil
		}
		hint := "start it with `masir daemon start`, or `masir connect`"
		if serviceIsInstalled() { // connect leaves a stopped service to its owner
			hint = "the masir service is stopped; start it with `masir daemon start`"
		}
		fmt.Printf("\n%s %s\n%s\n\n", ui.Bold("Masir Daemon"), ui.Red("○ Inactive (not running)"), ui.Tree([][2]string{{"", ui.Dim(hint)}}))
		warnLeftover(left)
		return nil
	}
	st, err := promptStatus(c)
	if err != nil {
		return err
	}
	check := a.boolean("check", true)
	var left leftover.Found
	if !st.TunRunning {
		left = findLeftover(appCtx)
	}

	if a.boolean("json", false) {
		raw, _ := protojson.Marshal(st)
		out := map[string]any{"status": json.RawMessage(raw)}
		addLeftover(out, left)
		if check {
			out["connectivity"] = measureConnectivity(c, st, nil)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return appCtx.Err()
	}
	printStatus(st)
	if left.Any() {
		fmt.Println()
		warnLeftover(left)
	}
	if check {
		conn := showConnectivity(c, st)
		if verifiedForStar(st, conn) && st.GeoUpdatedAt != "" && !st.LatestRelease.GetAvailable() {
			starWin(true)
		}
	}
	return appCtx.Err()
}

func printStatus(st *pb.Status) {
	priv := ui.Dim("unprivileged")
	if st.Privileged {
		priv = ui.Yellow("privileged")
	}
	how := "background"
	if st.ServiceInstalled {
		how = "service"
	}
	fmt.Printf("\n%s %s %s %s\n", ui.Bold("Masir Daemon"), ui.Dim(st.Version), ui.Green("● Active"),
		ui.Dim("(")+priv+ui.Dim(", "+how+")"))
	daemonRows := [][2]string{
		{"Serving", fmt.Sprintf("%s (uid %d)", ui.Visual(st.ServedUser), st.ServedUid)},
		{"Uptime", formatUptime(time.Duration(st.UptimeSeconds)*time.Second) +
			ui.Dim(time.Now().Add(-time.Duration(st.UptimeSeconds)*time.Second).Format(" (since 2006-01-02 15:04:05)"))},
	}
	if r := st.LatestRelease; r.GetAvailable() {
		daemonRows = append(daemonRows, [2]string{"Update", ui.Yellow(r.LatestVersion+" is available") + ui.Dim(" — `masir update`")})
	}
	fmt.Println(ui.Tree(daemonRows))

	set := st.Settings
	fmt.Println()
	head := ui.Bold("Xray Core") + " " + ui.Dim("v"+st.XrayVersion) + " "
	switch {
	case st.LastError != "":
		fmt.Println(head + ui.Red("● Error"))
	case st.XrayRunning:
		fmt.Println(head + ui.Green("● Active"))
	default:
		fmt.Println(head + ui.Yellow("○ Inactive (masir is off)"))
	}

	var rows [][2]string
	if st.XrayRunning {
		mode := ui.Blue("Mixed Proxy")
		if st.TunRunning {
			mode = ui.Green("TUN (system-wide routing)")
		}
		rows = append(rows, [2]string{"Mode", mode})
	}
	rows = append(rows, [2]string{"Routing Fallback", fallbackText(set.GetFallback())})
	if !set.GetRulesEnabled() {
		rows = append(rows, [2]string{"Rules", ui.Yellow("OFF") + ui.Dim(" (`masir rules enable --all` turns them on)")})
	}
	alwaysOn := ui.Gray("OFF")
	if set.GetAlwaysOnProxy() {
		alwaysOn = ui.Green("ON") + ui.Dim(" (the proxy stays up while masir is off)")
	}
	rows = append(rows, [2]string{"Always-on Proxy", alwaysOn})
	// The active proxy is named in Connectivity; here only what needs attention.
	switch {
	case st.ActiveConfigId == "":
		rows = append(rows, [2]string{"Active Proxy", ui.Dim("none — pick one with `masir use`")})
	case st.ActiveStale:
		rows = append(rows, [2]string{"Active Proxy", st.ActiveConfigName + ui.Yellow(" (no longer in its subscription; still used)")})
	}
	port := fmt.Sprintf("%d", set.GetProxyPort())
	if st.ProxyRunning {
		port = st.ProxyAddress
	}
	if set.GetAllowLan() {
		port += ui.Dim(" (LAN allowed)")
	}
	rows = append(rows,
		[2]string{"Proxy Port", port},
		[2]string{"DoH DNS", set.GetDohDns()},
		[2]string{"DNS Servers", strings.Join(set.GetDnsServers(), ", ")},
	)
	if st.TunRunning {
		rows = append(rows, [2]string{"Local DNS", localDNSText(set.GetTunGateway())})
	}
	if lvl := set.GetXrayLogLevel(); lvl != "" {
		rows = append(rows, [2]string{"Xray Log", lvl})
	}
	switch geo := st.GeoUpdatedAt; {
	case geo == "":
		rows = append(rows, [2]string{"Geo Data", ui.Yellow("missing; geosite:/geoip: rules won't work") + ui.Dim(" — `masir update geo` ("+st.GeoDir+")")})
	default:
		if t, err := time.Parse(time.RFC3339, geo); err == nil {
			rows = append(rows, [2]string{"Geo Data", t.Local().Format("2006-01-02") + ui.Dim(" ("+formatAge(time.Since(t))+" ago, "+st.GeoDir+")")})
		}
	}
	if !st.TunAvailable && set.GetTun() {
		rows = append(rows, [2]string{"TUN", ui.Yellow("on, but needs " + privilegeName + ": `masir connect` sets it up")})
	}
	if ends := st.TunTrialEndsAtMs; ends != 0 {
		left := max(time.Until(time.UnixMilli(ends)).Round(time.Second), 0)
		rows = append(rows, [2]string{"TUN", ui.Yellow(fmt.Sprintf("on trial: it turns off in %s unless the session that connected confirms it", left))})
	}
	if st.FellBackRules > 0 {
		rows = append(rows, [2]string{"Rules", ui.Yellow(fmt.Sprintf("%d rule(s) lost their pinned proxy; see `masir rules list`", st.FellBackRules))})
	}
	if len(st.RuleProblems) > 0 {
		var tags []string
		suspended := false
		for _, p := range st.RuleProblems {
			tags = append(tags, p.RuleTag)
			suspended = suspended || p.Suspended
		}
		text := fmt.Sprintf("%s can't run with the installed geo data (%s); `masir rules check` shows why", counted(len(tags), "rule"), strings.Join(tags, ", "))
		if suspended {
			text += "; masir is running without the suspended ones"
		}
		rows = append(rows, [2]string{"Rules", ui.Red(text)})
	}
	if st.LastError != "" {
		rows = append(rows, [2]string{"Error", ui.Red(actionMessage(errors.New(st.LastError), "couldn't apply the connection settings. Run masir logs for details"))})
	}
	if !st.XrayRunning && st.LastError == "" {
		rows = append(rows, [2]string{"", ui.Dim("turn it on with `masir connect` (or `masir connect --proxy` for proxy only)")})
	}
	fmt.Println(ui.Visual(ui.Tree(rows))) // names and errors in display order, once
}

func fallbackText(f pb.Fallback) string {
	if f == pb.Fallback_FALLBACK_PROXY {
		return ui.Cyan("Proxy") + ui.Dim(" (unmatched traffic goes through the active proxy)")
	}
	return ui.Green("Direct") + ui.Dim(" (unmatched traffic skips the proxy)")
}

func formatUptime(d time.Duration) string {
	d = d.Round(time.Second)
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

type probeResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
	Error     string `json:"error,omitempty"`
	Skipped   string `json:"skipped,omitempty"`
}

type connectivity struct {
	Internet  probeResult `json:"internet"`
	Proxy     probeResult `json:"proxy"`
	ProxyName string      `json:"proxyName,omitempty"`
	// SubscriptionIssue is why the active proxy may have stopped: its subscription
	// expired or used up its traffic.
	SubscriptionIssue string `json:"subscriptionIssue,omitempty"`
	// NamesFail says that the tunnel is up and host names don't resolve, which looks like
	// a filtered network from the outside and isn't.
	NamesFail bool `json:"namesFail,omitempty"`
}

// showConnectivity prints the Connectivity section: direct internet and the active
// proxy, each with its own spinner, filled in the moment each answers.
func showConnectivity(c pb.DaemonServiceClient, st *pb.Status) *connectivity {
	fmt.Println("\n" + ui.Bold("Connectivity"))
	proxy := ui.LiveRow{Label: "Proxy"}
	if st.ActiveConfigId != "" {
		proxy.Prefix = ui.Cyan(ui.Visual(st.ActiveConfigName))
	}
	live := ui.NewLive(ui.LiveRow{Label: "Internet"}, proxy)
	conn := measureConnectivity(c, st, func(row int, r probeResult) { live.Set(row, r.text()) })
	live.Stop()
	conn.verdict()
	return conn
}

// measureConnectivity probes the internet directly and the active proxy through the
// daemon (the config itself, whatever the routing mode sends through it), in parallel.
// Both stop when the user quits.
func measureConnectivity(c pb.DaemonServiceClient, st *pb.Status, done func(row int, r probeResult)) *connectivity {
	conn := &connectivity{ProxyName: st.ActiveConfigName}
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		// Its own check: the direct probe looks names up outside the tunnel, so it can work.
		conn.NamesFail = st.TunRunning && !namesResolve(appCtx)
	}()
	go func() {
		defer wg.Done()
		conn.SubscriptionIssue = subscriptionIssue(c, st)
	}()
	go func() {
		defer wg.Done()
		conn.Internet = probeInternet(c)
		if done != nil {
			done(0, conn.Internet)
		}
	}()
	go func() {
		defer wg.Done()
		conn.Proxy = probeProxy(c, st)
		if done != nil {
			done(1, conn.Proxy)
		}
	}()
	wg.Wait()
	return conn
}

var namesResolve = localdns.NamesResolve // replaced in tests

// probeInternet measures the internet without masir's routing. It has to run in the
// daemon: while TUN is on, a request from the CLI goes back into Xray and follows the
// rules, so the "Internet" row could really be testing the proxy (and pay a TUN hop).
// This uses the same temporary-instance, fastest-of-two measurement as the proxy row.
func probeInternet(c pb.DaemonServiceClient) probeResult {
	ctx, cancel := context.WithTimeout(appCtx, limits.Action) // the daemon answers within less
	defer cancel()
	res, err := c.TestLatency(ctx, &pb.TestLatencyRequest{
		XrayConfigJson: directProbeConfig,
		ProbeUrl:       probeURL,
	})
	if err == nil {
		if res.Error != "" {
			return probeResult{Error: shortErr(errors.New(res.Error))}
		}
		return probeResult{OK: true, LatencyMs: res.LatencyMs}
	}
	// The RPC itself failed (daemon restarting, old daemon, transport error).
	// Fall back to a plain request from here so status still answers something.
	return probeInternetDirect()
}

func probeInternetDirect() probeResult {
	ctx, cancel := context.WithTimeout(appCtx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	start := time.Now()
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		cliDiagnostic("Probe internet", err)
		return probeResult{Error: shortErr(err)}
	}
	resp.Body.Close()
	return probeResult{OK: true, LatencyMs: time.Since(start).Milliseconds()}
}

func probeProxy(c pb.DaemonServiceClient, st *pb.Status) probeResult {
	switch {
	case st.ActiveConfigId == "":
		return probeResult{Skipped: "no proxy selected"}
	case st.ActiveStale:
		return probeResult{Skipped: "the selected proxy left its subscription"}
	}
	ctx, cancel := context.WithTimeout(appCtx, limits.Action)
	defer cancel()
	var r probeResult
	err := probe(ctx, c, st.ActiveSubscriptionId, []string{st.ActiveConfigId}, func(_ string, l *pb.LatencyResult) {
		if l.Error != "" {
			probeErr := errors.New(l.Error)
			cliDiagnostic("Probe proxy", probeErr)
			r = probeResult{Error: shortErr(probeErr)}
		} else {
			r = probeResult{OK: true, LatencyMs: l.LatencyMs}
		}
	})
	if err != nil && !r.OK && r.Error == "" {
		cliDiagnostic("Probe proxy", err)
		r.Error = shortErr(err)
	}
	return r
}

// subscriptionIssue names the likeliest reason a proxy stops working: its
// subscription expired or used up its traffic.
func subscriptionIssue(c pb.DaemonServiceClient, st *pb.Status) string {
	if st.ActiveSubscriptionId == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
	defer cancel()
	res, err := c.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: st.ActiveSubscriptionId})
	if err != nil {
		return ""
	}
	return subscriptionProblem(res.Subscription)
}

func subscriptionProblem(sub *pb.Subscription) string {
	u := sub.GetUsage()
	if u == nil {
		return ""
	}
	switch {
	case u.ExpireAtMs > 0 && u.ExpireAtMs < time.Now().UnixMilli():
		return fmt.Sprintf("Subscription %q expired on %s.", sub.Name, time.UnixMilli(u.ExpireAtMs).Format("2006-01-02"))
	case u.TotalBytes > 0 && u.UploadBytes+u.DownloadBytes >= u.TotalBytes:
		return fmt.Sprintf("Subscription %q has used up its traffic.", sub.Name)
	}
	return ""
}

func (r probeResult) text() string {
	switch {
	case r.Skipped != "":
		return ui.Dim("– " + r.Skipped)
	case r.OK:
		return ui.Green("✔") + " " + latencyText(&pb.LatencyResult{LatencyMs: r.LatencyMs})
	default:
		return ui.Red("✖ " + ui.Visual(r.Error))
	}
}

func (c *connectivity) verdict() {
	if appCtx.Err() != nil {
		return
	}
	switch {
	case c.Proxy.OK && c.NamesFail:
		fmt.Println(ui.Red("✖") + " The proxy works, but host names don't resolve. `masir doctor` checks DNS.")
	case c.Internet.OK && c.Proxy.Skipped != "" && c.NamesFail:
		fmt.Println(ui.Red("✖") + " The internet works, but host names don't resolve. `masir doctor` checks DNS.")
	case c.Internet.OK && c.Proxy.OK:
		fmt.Println(ui.Green("✔") + " Online, and the active proxy works.")
	case c.Proxy.OK:
		fmt.Println(ui.Yellow("▲") + " The proxy works, but direct internet doesn't (expected on filtered networks).")
	case c.Internet.OK && c.Proxy.Skipped == "" && c.SubscriptionIssue != "":
		fmt.Println(ui.Red("✖") + " Online, but the active proxy doesn't respond. " + ui.Visual(c.SubscriptionIssue))
	case c.Internet.OK && c.Proxy.Skipped == "":
		fmt.Println(ui.Yellow("▲") + " Online, but the active proxy doesn't respond. Try another: `masir use --fastest`.")
	case c.Internet.OK:
		fmt.Println(ui.Green("✔") + " Online.")
	default:
		fmt.Println(ui.Red("✖") + " No connectivity.")
	}
}

// failed reports whether masir, being on, doesn't do what it is on for: the active proxy
// doesn't respond, host names don't resolve, or nothing answers at all (nil: not even the
// daemon). Direct internet alone may fail: on a filtered network it does.
func (c *connectivity) failed() bool {
	return c == nil || !c.Proxy.OK && c.Proxy.Skipped == "" || !c.Internet.OK && !c.Proxy.OK || c.NamesFail
}

// advice is what to try about a connection that failed.
func (c *connectivity) advice() advice {
	if c == nil || c.Proxy.OK || c.Proxy.Skipped != "" {
		return advice{"See what is wrong:", []string{"masir doctor"}}
	}
	return advice{"Try another server:", []string{"masir use --fastest"}}
}

func shortErr(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "context canceled") || strings.Contains(msg, "Canceled"):
		return "cancelled"
	case strings.Contains(msg, "Client.Timeout") || strings.Contains(msg, "deadline"):
		return "timeout"
	}
	return actionMessage(err, "unreachable")
}

// formatAge is a rough duration: minutes, hours or days.
func formatAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// localDNSText is where this system's lookups go while the tunnel is up.
func localDNSText(tunGateway string) string {
	address, loopback := localdns.Endpoint(tunGateway)
	if loopback {
		return address + ui.Dim(" (loopback)")
	}
	return address + ui.Dim(" (the tunnel)")
}
