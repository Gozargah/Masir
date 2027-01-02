package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

var (
	cachedClient         pb.DaemonServiceClient
	cachedClientFromDial bool
)

// resetCachedClient forgets the cached client, e.g. before starting a fallback daemon.
func resetCachedClient() {
	cachedClient = nil
	cachedClientFromDial = false
}

// liveSocket is where a daemon answers right now.
func liveSocket() (string, bool) { return client.LiveSocket() }

// daemonAlive reports whether any daemon answers.
func daemonAlive() bool { return client.Alive() }

// Hooks so tests can exercise the real daemon() cached-client path without
// starting or contacting a host daemon.
var (
	daemonAliveFn = daemonAlive
	daemonEnsure  = ensureDaemon
	daemonDial    = dial
)

// daemon returns a client, starting a background daemon first if none answers.
func daemon() (pb.DaemonServiceClient, error) {
	if cachedClient != nil {
		// A client obtained by dial() can outlive the daemon it was created for.
		// Test-injected clients aren't marked as dialed and are returned as-is.
		if !cachedClientFromDial || daemonAliveFn() {
			return cachedClient, nil
		}
		resetCachedClient()
	}
	if err := daemonEnsure(true); err != nil { // idle: only `masir connect` starts Xray
		return nil, err
	}
	return daemonDial()
}

// runningDaemon returns a client only if a daemon already answers; it never starts one.
func runningDaemon() (pb.DaemonServiceClient, bool) {
	if !daemonAliveFn() {
		return nil, false
	}
	c, err := daemonDial()
	return c, err == nil
}

// dial connects to whichever daemon answers; see client.Dial.
func dial() (pb.DaemonServiceClient, error) {
	_, c, err := client.DialWithSource("cli") // the process ends soon after; nothing to close
	if err != nil {
		return nil, err
	}
	cachedClient = c
	cachedClientFromDial = true
	return c, nil
}

// appCtx ends when the user quits: Ctrl-C, SIGTERM, or the terminal closing. Every
// daemon call and latency probe derives from it, so quitting cancels them all.
var appCtx = context.Background()

// rpc is a context for one daemon call. Fetching a subscription can take a while.
func rpc() (context.Context, context.CancelFunc) {
	return context.WithTimeout(appCtx, 90*time.Second)
}

// statusTimeout bounds the status call of the commands people run to find out what is
// wrong. The daemon answers it only between changes, so one that hangs would leave them
// waiting in silence for as long as rpc allows.
var statusTimeout = 8 * time.Second

// promptStatus reads the daemon's status within statusTimeout.
func promptStatus(c pb.DaemonServiceClient) (*pb.Status, error) {
	ctx, cancel := context.WithTimeout(appCtx, statusTimeout)
	defer cancel()
	res, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
	if status.Code(err) == codes.DeadlineExceeded {
		return nil, &userError{
			headline: fmt.Sprintf("The masir daemon is running, but it didn't answer within %s.", statusTimeout),
			advice:   advice{"It may be busy applying a change. If it stays like this, look at its log or restart it:", []string{"masir logs", "masir daemon restart"}},
			cause:    err,
		}
	}
	return res.GetStatus(), err
}

// cancelled reports whether err means the user quit, rather than a failure.
func cancelled(err error) bool {
	if ui.IsCancel(err) || errors.Is(err, context.Canceled) {
		return true
	}
	return status.Code(err) == codes.Canceled || appCtx.Err() != nil
}

// rpcTimeoutShort bounds calls a person is waiting on interactively, like completions.
const rpcTimeoutShort = 3 * time.Second

// callOnce performs one RPC without interactive recovery. Machine-readable commands
// use it so a daemon refusal cannot open a prompt or change unrelated settings.
func callOnce[T any](fn func(ctx context.Context, c pb.DaemonServiceClient) (T, error)) (T, error) {
	var zero T
	c, err := daemon()
	if err != nil {
		return zero, err
	}
	ctx, cancel := rpc()
	defer cancel()
	return fn(ctx, c)
}

// callLimited is callOnce for what the daemon itself ends after limit, as it does a fetch. It
// waits a little longer, so that the daemon's own message is what a person reads.
func callLimited[T any](limit time.Duration, fn func(ctx context.Context, c pb.DaemonServiceClient) (T, error)) (T, error) {
	var zero T
	c, err := daemon()
	if err != nil {
		return zero, err
	}
	ctx, cancel := context.WithTimeout(appCtx, limit+limits.Grace)
	defer cancel()
	return fn(ctx, c)
}

// call runs one daemon call with a fresh context.
func call[T any](fn func(ctx context.Context, c pb.DaemonServiceClient) (T, error)) (T, error) {
	var zero T
	res, err := callOnce(fn)
	if err == nil || inRulesPrompt || errorReason(err) != "RULES_BROKEN" {
		return res, err
	}
	// The daemon won't start or change Xray while rules can't be built. It has said what
	// is wrong; the user decides, and the call that was refused is tried once more.
	resume := ui.PauseSpinner() // it would draw over the question
	retry, problems, perr := brokenRulesFlow()
	resume()
	if perr != nil {
		return zero, perr
	}
	if !retry {
		return zero, &userError{
			headline: brokenRulesHeadline(len(problems)),
			details:  problemText(problems),
			advice:   brokenRulesAdvice(problems),
			note:     "Nothing was changed.",
		}
	}
	return callOnce(fn)
}

// errorReason is the masir ErrorInfo reason on a status error, e.g. "ROOT_REQUIRED".
func errorReason(err error) string { return client.ErrorReason(err) }

// message turns an error into what the user reads: the daemon's message without the
// gRPC wrapping, or what to do when the daemon can't be reached.
func message(err error) string {
	if ue, ok := asUserError(err); ok {
		return ue.Error()
	}
	msg, adv := describe(err)
	if adv.empty() {
		return msg
	}
	return msg + "\n" + adv.plain()
}

// describe splits an error into what went wrong and what to do about it, so the UI can
// show them in separate places.
// specializedDescribe reports whether describe has a failure-specific mapping
// that a prefixed caller must keep instead of its generic action copy.
func specializedDescribe(err error) bool {
	var own ownError
	if errors.As(err, &own) {
		return true
	}
	if _, ok := asUserError(err); ok {
		return true
	}
	var se *client.StartError
	if errors.As(err, &se) {
		return true
	}
	st, ok := status.FromError(err)
	if !ok {
		return false
	}
	if st.Code() == codes.Unavailable && strings.Contains(st.Message(), "connection error") {
		return true
	}
	if st.Code() == codes.Unimplemented || errorReason(err) == "RULES_BROKEN" {
		return true
	}
	return false
}

func describe(err error) (string, advice) {
	if ue, ok := asUserError(err); ok {
		return ue.headline, ue.advice
	}
	var se *client.StartError
	if errors.As(err, &se) {
		return se.Error(), startAdvice(se)
	}
	var own ownError
	if errors.As(err, &own) && err.Error() == own.Error() { // nothing was wrapped around it
		return own.Error(), advice{}
	}
	st, ok := status.FromError(err)
	if !ok {
		if strings.Contains(err.Error(), "://") || strings.Contains(err.Error(), "dial tcp") || strings.Contains(err.Error(), "rpc error:") {
			return actionMessage(err, "Masir couldn't complete the request"), actionAdvice(err)
		}
		return err.Error(), advice{}
	}
	// The daemon itself answers Unavailable when a subscription provider can't be
	// reached; only a failed connection to the daemon means the daemon is gone.
	if st.Code() == codes.Unavailable && strings.Contains(st.Message(), "connection error") {
		return "Can't reach the masir daemon", advice{"Start it with:", []string{"masir daemon start"}}
	}
	if st.Code() == codes.Unimplemented {
		return "The running masir daemon is older than this masir", staleDaemonAdvice()
	}
	if errorReason(err) == "RULES_BROKEN" {
		return "Some rules can't be built.", advice{"Review your rules:", []string{"masir rules check"}}
	}
	return actionMessage(err, "Masir couldn't complete the request"), actionAdvice(err)
}

// startAdvice points at the daemon's own output. The failure already names the sockets;
// repeating them here would only make the report longer.
func startAdvice(se *client.StartError) advice {
	if se.LogPath == "" {
		return advice{}
	}
	return advice{text: "The daemon's own output is in " + se.LogPath + "."}
}

// startDetail is what the daemon wrote before it failed, for a report with room for it.
func startDetail(err error) string {
	var se *client.StartError
	if !errors.As(err, &se) {
		return ""
	}
	return se.Detail()
}

// showError prints a failure the way the rest of masir looks.
func showError(err error) {
	if ue, ok := asUserError(err); ok {
		printFailure(ue.headline, ue.details, ue.advice, ue.note)
		return
	}
	msg, adv := describe(err)
	printFailure(msg, startDetail(err), adv, "")
}

var portRe = regexp.MustCompile(`:(\d{2,5}): bind: address already in use`)

var lookPath = exec.LookPath

// explain turns errors that come from the system into what to do about them.
func explain(msg string) advice {
	lower := strings.ToLower(msg)
	switch {
	case containedFn() && strings.Contains(lower, "failed to start proxy") &&
		(strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "no such file or directory")):
		return containerTunAdvice // the capability or the device is missing
	case strings.Contains(lower, "failed to add system route") && strings.Contains(lower, "file exists"):
		return advice{"Another VPN or TUN app already routes your traffic. Quit it, then run:", []string{"masir connect"}}
	case strings.Contains(lower, "local dns") && (strings.Contains(lower, "address already in use") || strings.Contains(lower, "only one usage of each socket address")):
		return advice{text: "Masir's local DNS port 53 is already in use. Stop the other DNS server or VPN using it, then connect again."}
	case strings.Contains(lower, "local dns") && strings.Contains(lower, "permission denied"):
		return advice{"The daemon isn't allowed to use port 53 for its local DNS. Install the service again to give it that permission:", []string{"masir daemon enable"}}
	case strings.Contains(lower, "needs systemd-resolved or nftables"):
		if _, err := lookPath("apk"); err == nil { // Alpine has no systemd-resolved to turn on
			return advice{"Masir can't keep DNS inside the tunnel on this system. Install nftables as root, then connect again:", []string{"apk add nftables"}}
		}
		return advice{text: "Masir can't keep DNS inside the tunnel on this system. Install nftables or turn on systemd-resolved, then connect again."}
	case strings.Contains(lower, "/etc/resolv.conf still points to it"):
		return advice{"systemd-resolved is stopped, but this system still uses it for DNS. Start it, then connect again:", []string{asRootCommand("systemctl start systemd-resolved")}}
	case strings.Contains(lower, "set up the dns firewall rule"):
		return advice{"nftables refused the rule that keeps DNS inside the tunnel. The log says why:", []string{"masir logs"}}
	case strings.Contains(lower, "resolvconf did not apply"):
		return advice{"/etc/resolvconf.conf keeps masir from handling this system's DNS. Remove resolvconf=NO or inclusive_interfaces there, or use proxy mode:", []string{"masir connect --proxy"}}
	case strings.Contains(lower, "default route not found"):
		return advice{text: "This computer has no default route, so there is no way out for the tunnel. Connect it to a network, then try again."}
	case strings.Contains(lower, "needs a second routing table"):
		return advice{"The tunnel needs a second routing table. Add it, then restart the computer:", []string{asRootCommand("sysrc -f /boot/loader.conf net.fibs=2")}}
	case strings.Contains(lower, "address already in use"):
		if m := portRe.FindStringSubmatch(msg); m != nil {
			return advice{fmt.Sprintf("Port %s is taken by another program. Quit it, or move masir to another port, for example:", m[1]),
				[]string{"masir settings set mixedPort 7891"}}
		}
		return advice{text: "A port masir needs is taken by another program. Quit the other VPN or proxy, then try again."}
	case strings.Contains(lower, "configure tunnel routes") || strings.Contains(lower, "failed to start proxy >") && !strings.Contains(lower, "wintun"):
		return advice{"The daemon's log has what the system answered:", []string{"masir logs"}}
	case strings.Contains(lower, "operation not permitted") && strings.Contains(lower, "tun"):
		return advice{"TUN needs the daemon to run as root. Set that up once:", []string{"masir daemon enable"}}
	case strings.Contains(lower, "wintun.dll"):
		return advice{"TUN on Windows needs wintun.dll beside masir.exe; the service writes it there from masir.exe when it starts. " +
			"Reinstall the service, and look at the log if this persists:", []string{"masir daemon enable", "masir logs"}}
	case strings.Contains(lower, "failed to load code") || strings.Contains(lower, "failed to check code"):
		return advice{"That category isn't in the installed geo data (Loyalsoldier/v2ray-rules-dat): geoip.dat has every " +
			"two-letter country code plus lists such as private, google, telegram, netflix and cloudflare. Fetch the latest data:",
			[]string{"masir update geo"}}
	case strings.Contains(lower, "geosite") || strings.Contains(lower, "geoip.dat"):
		return advice{"geosite: and geoip: rules need geoip.dat and geosite.dat next to the masir executable. Download them:", []string{"masir update geo"}}
	case strings.Contains(lower, "dial") && strings.Contains(lower, "permission denied") && selinuxEnforcing():
		return advice{"SELinux is blocking the daemon's network connections. " +
			"Relabel the service binary so the daemon may use the network, and the service restarts:",
			[]string{"masir daemon label"}}
	case strings.Contains(lower, "permission denied"):
		return advice{"masir doesn't have permission to write there. If it's the system service or a root-owned file, do this once:",
			[]string{"masir daemon enable", "masir update"}}
	case strings.Contains(lower, "read-only file system"):
		return advice{text: "That location is read-only. Move masir (and its geo files) somewhere you can write."}
	case strings.Contains(lower, "no space left on device"):
		return advice{text: "The disk is full. Free some space, then try again."}
	case strings.Contains(lower, "text file busy"):
		return advice{text: "The file is still running. Try again in a moment."}
	case strings.Contains(lower, "being used by another process"):
		return advice{text: "Another process is using the file. Close it, then try again."}
	case strings.Contains(lower, "no such host") || strings.Contains(lower, "name resolution"):
		return advice{"The name didn't resolve. Check your connection and DNS; this shows both:", []string{"masir status"}}
	case strings.Contains(lower, "connection refused"):
		return advice{"Nothing accepted the connection. Check the address and port, or switch proxy:", []string{"masir use"}}
	case strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timed out"):
		return advice{"The request timed out. Check your connection, or try another proxy:", []string{"masir use --fastest"}}
	case strings.Contains(lower, "which masir doesn't allow"): // it says what to change
		return advice{}
	case strings.Contains(lower, "certificate") || strings.Contains(lower, "tls handshake"):
		return advice{text: "TLS failed. The network may be filtered, or the server's certificate is wrong."}
	case strings.Contains(lower, "401") || strings.Contains(lower, "403") || strings.Contains(lower, "404") || strings.Contains(lower, "429"):
		return advice{"The provider rejected the request. The subscription may have expired or be rate-limited. Try refreshing it:", []string{"masir sub update"}}
	}
	return advice{}
}

// errReported means the command already told the user what went wrong.
var errReported = errors.New("reported")

// ownError is a failure masir described itself, so it is shown as it is.
type ownError struct{ error }

func (e ownError) Unwrap() error { return errors.Unwrap(e.error) }

// fail reports in masir's own words. What is put into them isn't masir's: a value that was
// typed or a system error may hold a subscription's address, which is a secret.
func fail(format string, a ...any) error {
	for i, v := range a {
		switch v := v.(type) {
		case string:
			a[i] = hideAddresses(v)
		case error:
			if hidden := hideAddresses(v.Error()); hidden != v.Error() {
				a[i] = hiddenError{v, hidden}
			}
		}
	}
	return ownError{fmt.Errorf(format, a...)}
}

// hiddenError is an error shown without the addresses in it.
type hiddenError struct {
	error
	shown string
}

func (e hiddenError) Error() string { return e.shown }
func (e hiddenError) Unwrap() error { return e.error }

var address = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s"'<>]+`)

// hideAddresses leaves only the scheme of each address in s: a provider's token can be
// anywhere after it, and a server's link is all secret.
func hideAddresses(s string) string { return address.ReplaceAllString(s, "${1}…") }

// staleDaemonAdvice says how to run a daemon that matches this masir: the root service
// keeps its own copy of masir, which only `daemon enable` or `update` replaces.
func staleDaemonAdvice() advice {
	if service.Installed() {
		return advice{"Install the new one into the service:", []string{"masir daemon enable"}}
	}
	return advice{"Restart it to run this version:", []string{"masir daemon restart"}}
}
