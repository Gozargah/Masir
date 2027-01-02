// Package failure translates operational errors into safe guidance for Masir clients.
package failure

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FirstSkipped introduces why a subscription's servers can't be used. The daemon writes
// what follows it from fixed phrases, so it is safe to show.
const FirstSkipped = "none of its servers can be used. The first one:"

// What the daemon says when it ended a wait for the internet, so both clients know it.
const (
	// DownloadStopped is a download that brought nothing for limits.Stall.
	DownloadStopped = "The download stopped. Try again."
	// CheckTimedOut is an update check that reached limits.Action.
	CheckTimedOut = "GitHub didn't answer in time"
)

func skippedHint(msg string) string {
	_, reason, ok := strings.Cut(msg, FirstSkipped+" ")
	if !ok {
		return ""
	}
	reason, _, _ = strings.Cut(reason, "; via proxy")
	return "none of the servers can be used. The first one: " + reason
}

// Only app-authored text reaches a notice, banner or tooltip. The same error
// may contain multiple RPC, HTTP and installer diagnostics.
func errorHint(err error, fallback string) string {
	code := status.Code(err)
	msg := strings.ToLower(err.Error())
	switch {
	case code == codes.Unavailable && strings.Contains(status.Convert(err).Message(), "connection error"):
		return "Masir lost contact with the background service. Try again in a moment"
	case code == codes.Unimplemented:
		return "update Masir to use this feature"
	case client.ErrorReason(err) == "ROOT_REQUIRED":
		return "install the background service to use tunnel mode"
	case client.ErrorReason(err) == "RULES_BROKEN":
		return "some rules can't be built. Review them with masir rules check"
	case code == codes.FailedPrecondition && strings.Contains(msg, "select a config before using the proxy fallback"):
		return "select a server before using the proxy fallback"
	case code == codes.FailedPrecondition && strings.Contains(msg, "can't be enabled:"):
		return "some rules can't be built with the installed geo data. Review them with masir rules check"
	case strings.Contains(msg, "couldn't save the updated subscription"):
		return "Masir fetched the servers but couldn't save them. Check disk space and permissions"
	case code == codes.PermissionDenied && verificationFailure(msg):
		return "Masir couldn't verify the update. Try downloading it again"
	case code == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded):
		return "the request timed out. Try again"
	case code == codes.PermissionDenied || errors.Is(err, os.ErrPermission):
		return "permission denied. Check your access and try again"
	case code == codes.AlreadyExists:
		return "this item already exists"
	}
	if hint := skippedHint(err.Error()); hint != "" {
		return hint
	}
	switch {
	case strings.Contains(err.Error(), DownloadStopped):
		return strings.TrimSuffix(DownloadStopped, ".")
	case strings.Contains(err.Error(), CheckTimedOut):
		return "try again later"
	case strings.Contains(msg, "can't be built with the installed geo data"):
		return "some rules can't be built. Review them with masir rules check"
	case strings.Contains(msg, "select a config before using the proxy fallback"):
		return "select a server before using the proxy fallback"
	case strings.Contains(msg, "can't be enabled:"):
		return "some rules can't be built with the installed geo data. Review them with masir rules check"
	case strings.Contains(msg, "doesn't allow while it runs with root rights"):
		return "Masir blocked a local file in this config. Choose a different server"
	case strings.Contains(msg, "isn't installed") && (strings.Contains(msg, "geoip.dat") || strings.Contains(msg, "geosite.dat")):
		return "the geo data is missing. Run masir update geo"
	case strings.Contains(msg, "is the target of rule"):
		return "that outbound is used by a rule. Change or remove the rule first"
	case strings.Contains(msg, "xray is not running"):
		return "Masir isn't connected yet. Connect first"
	case strings.Contains(msg, "an update is already running"):
		return "an update is already running. Pause or stop it first"
	case strings.Contains(msg, "no update is running"):
		return "no update is running"
	case strings.Contains(msg, "the update isn't paused"):
		return "the update isn't paused"
	case strings.Contains(msg, "update is installing and can't be interrupted"):
		return "the update is installing and can't be interrupted now"
	case strings.Contains(msg, "updates are unavailable"):
		return "updates are unavailable right now"
	case strings.Contains(msg, "predates update channels"):
		return "update Masir before switching release channels"
	case strings.Contains(msg, "without the tunnel"):
		return "Masir restarted without the tunnel. Reconnect to restore it"
	case strings.Contains(msg, "preflight failed"):
		return "the update failed its compatibility check"
	case strings.Contains(msg, "bad status 5") || strings.Contains(msg, "status code 5"):
		return "the server is having trouble. Try again later"
	case strings.Contains(msg, "provider returned 401"), strings.Contains(msg, "provider returned 403"):
		return "the provider denied access. Check that your subscription is active"
	case strings.Contains(msg, "provider returned 404"), strings.Contains(msg, "provider returned 410"):
		return "the subscription link no longer works. Ask your provider for a new one"
	case strings.Contains(msg, "provider returned 5"):
		return "the provider is having trouble. Refresh again later"
	case strings.Contains(msg, "subscription is larger than 10mb"):
		return "the subscription exceeds the 10 MB limit"
	case strings.Contains(msg, "unrecognized subscription format"), strings.Contains(msg, "subscription json"):
		return "Masir couldn't read this subscription. Check the link with your provider"
	case strings.Contains(msg, "no usable servers"), strings.Contains(msg, "no usable configs"):
		return "no usable servers were found. Check the subscription link"
	case strings.Contains(msg, "permission declined"):
		return "administrator permission is required"
	case strings.Contains(msg, "local dns") && (strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage")):
		return "Masir's local DNS port 53 is busy. Stop the other DNS server or VPN using it, then try again"
	case strings.Contains(msg, "local dns") && strings.Contains(msg, "permission denied"):
		return "Masir isn't allowed to use DNS port 53. Install the background service again"
	case strings.Contains(msg, "needs systemd-resolved or nftables"):
		return "Masir can't handle DNS on this system. Install nftables, then connect again"
	case strings.Contains(msg, "/etc/resolv.conf still points to it"):
		return "this system's DNS service is stopped. Start systemd-resolved, then connect again"
	case strings.Contains(msg, "set up the dns firewall rule"):
		return "nftables refused Masir's DNS rule. Run masir logs to see why"
	case strings.Contains(msg, "resolvconf did not apply"):
		return "this system's resolvconf settings keep Masir from handling DNS. Check /etc/resolvconf.conf"
	case strings.Contains(msg, "default route not found"):
		return "this computer isn't connected to a network. Connect it, then try again"
	case strings.Contains(msg, "needs a second routing table"):
		return "the tunnel needs a second routing table. Add net.fibs=2 to /boot/loader.conf and restart"
	case strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address"):
		return "that port is busy. Choose another port"
	case strings.Contains(msg, "failed to start proxy >") || strings.Contains(msg, "configure tunnel routes:"):
		return tunnelHint(msg)
	case strings.Contains(msg, "no space left"):
		return "free up some disk space and try again"
	case verificationFailure(msg):
		return "Masir couldn't verify the update. Try downloading it again"
	case strings.Contains(msg, "certificate"), strings.Contains(msg, "tls handshake"):
		return "couldn't establish a secure connection. Check your network and try again"
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "timed out"), strings.Contains(msg, "deadline exceeded"):
		return "the request timed out. Try again"
	case strings.Contains(msg, "could not be reached"), strings.Contains(msg, "no such host") || strings.Contains(msg, "network is unreachable") || strings.Contains(msg, "offline") || strings.Contains(msg, "connection refused") || strings.Contains(msg, "dial tcp"):
		return "check your internet connection and try again"
	case strings.Contains(msg, "login items"):
		return "allow Masir in Login Items"
	case strings.Contains(msg, "permission denied") && code != codes.Unknown:
		// The service said so, which has administrator permission if it needs any.
		return "the system denied Masir permission for something it needs. Run masir logs to see what"
	case strings.Contains(msg, "permission denied") || strings.Contains(msg, "permission wasn't granted"):
		return "administrator permission is required"
	case strings.Contains(msg, "rate limit") || strings.Contains(msg, "429 too many requests"):
		return "too many requests. Try again later"
	}
	if code == codes.InvalidArgument {
		return "check the details you entered and try again"
	}
	return fallback
}

// tunnelHint says what the system refused of the tunnel. The daemon only tries to start one
// with administrator rights, so asking for those doesn't help, whatever the system's error is.
func tunnelHint(msg string) string {
	reason := ""
	for _, known := range []string{"permission denied", "operation not permitted", "operation not supported",
		"address family not supported", "no such device", "no such file or directory", "file exists", "device or resource busy"} {
		if strings.Contains(msg, known) {
			reason = " (" + known + ")"
			break
		}
	}
	what := "to set up the tunnel"
	switch {
	case strings.Contains(msg, "interface address fd00:"):
		what = "to give the tunnel an IPv6 address"
	case strings.Contains(msg, "interface address"):
		what = "to give the tunnel its address"
	case strings.Contains(msg, "route") || strings.Contains(msg, "routing rule"):
		what = "to route traffic into the tunnel"
	}
	return "the system refused " + what + reason + ". Run masir logs to see why"
}

func verificationFailure(msg string) bool {
	return strings.Contains(msg, "signature") || strings.Contains(msg, "checksum") ||
		strings.Contains(msg, "component hash") || strings.Contains(msg, "descriptor") ||
		strings.Contains(msg, "trusted component signing key") ||
		strings.Contains(msg, "component role or platform") ||
		strings.Contains(msg, "invalid component:") ||
		strings.Contains(msg, "requires exactly three components") ||
		strings.Contains(msg, "downgrade or replace a development daemon")
}

func RefreshHint(err error, saved bool) string {
	hint := Hint(err, "check the subscription link and try again")
	if hint == "Check your internet connection and try again." {
		if saved {
			return "Couldn't reach the provider. Your saved servers are still available."
		}
		return "Couldn't reach the provider. Try again later."
	}
	return hint
}

func Hint(err error, fallback string) string {
	hint := errorHint(err, fallback)
	if hint == "" {
		return ""
	}
	return strings.ToUpper(hint[:1]) + hint[1:] + "."
}
