package failure

import (
	"errors"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func withReason(t *testing.T, code codes.Code, reason, msg string) error {
	t.Helper()
	st := status.New(code, msg)
	detailed, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	return detailed.Err()
}

func TestHintPreconditionGuidance(t *testing.T) {
	if reason := client.ErrorReason(withReason(t, codes.FailedPrecondition, "RULES_BROKEN", "rules")); reason != "RULES_BROKEN" {
		t.Fatalf("reason = %q", reason)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{withReason(t, codes.FailedPrecondition, "RULES_BROKEN", "1 rule(s) can't be built"),
			"Some rules can't be built. Review them with masir rules check."},
		{client.Busy(), "Masir is busy. Try again."},
		{status.Error(codes.DeadlineExceeded, "context deadline exceeded"), "The request timed out. Try again."},
		{status.Error(codes.FailedPrecondition, "select a config before using the proxy fallback"),
			"Select a server before using the proxy fallback."},
		{status.Error(codes.FailedPrecondition, "can't be enabled: r1: missing geo"),
			"Some rules can't be built with the installed geo data. Review them with masir rules check."},
		{status.Error(codes.FailedPrecondition, "exit status 1: installer failed at /private/tmp/secret"),
			"Try installing the update again."},
		{status.Error(codes.FailedPrecondition, "/certificateFile reads a certificate from a file, which masir doesn't allow while it runs with root rights"),
			"Masir blocked a local file in this config. Choose a different server."},
		{status.Error(codes.FailedPrecondition, "geosite.dat isn't installed; `masir update geo` downloads it"),
			"The geo data is missing. Run masir update geo."},
		{status.Error(codes.FailedPrecondition, `outbound "alt" is the target of rule "r1": in use`),
			"That outbound is used by a rule. Change or remove the rule first."},
		{status.Error(codes.FailedPrecondition, "configure system DNS: local DNS 127.0.2.2:53 unavailable: listen udp 127.0.2.2:53: bind: permission denied"),
			"Masir isn't allowed to use DNS port 53. Install the background service again."},
		{status.Error(codes.FailedPrecondition, "configure system DNS: system DNS needs systemd-resolved or nftables: exec: \"nft\": not found"),
			"Masir can't handle DNS on this system. Install nftables, then connect again."},
		{status.Error(codes.FailedPrecondition, "configure system DNS: systemd-resolved isn't running, but /etc/resolv.conf still points to it"),
			"This system's DNS service is stopped. Start systemd-resolved, then connect again."},
		{status.Error(codes.FailedPrecondition, "configure system DNS: set up the DNS firewall rule: exit status 1: syntax error"),
			"Nftables refused Masir's DNS rule. Run masir logs to see why."},
		// The daemon has administrator rights when it starts a tunnel: these name what failed.
		{status.Error(codes.Internal, "multierr: app/proxyman/inbound: failed to start proxy > proxy/tun: failed to add interface address fd00::1/64 > permission denied | "),
			"The system refused to give the tunnel an IPv6 address (permission denied). Run masir logs to see why."},
		{status.Error(codes.Internal, "multierr: app/proxyman/inbound: failed to start proxy > proxy/tun: failed to add interface address fd00::1/64 > operation not supported | "),
			"The system refused to give the tunnel an IPv6 address (operation not supported). Run masir logs to see why."},
		{errors.New("configure tunnel routes: route traffic to the tunnel: permission denied"),
			"The system refused to route traffic into the tunnel (permission denied). Run masir logs to see why."},
		// A busy port isn't the tunnel's, whatever Xray was starting.
		{status.Error(codes.Internal, "multierr: app/proxyman/inbound: failed to start proxy > listen udp 127.0.0.1:7890: bind: address already in use | "),
			"That port is busy. Choose another port."},
		{status.Error(codes.Internal, "listen tcp 127.0.0.1:7890: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted."),
			"That port is busy. Choose another port."},
		{status.Error(codes.FailedPrecondition, "configure system DNS: local DNS 127.0.2.2:53 unavailable: listen udp 127.0.2.2:53: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted."),
			"Masir's local DNS port 53 is busy. Stop the other DNS server or VPN using it, then try again."},
		{status.Error(codes.Internal, "open /var/lib/x: permission denied"),
			"The system denied Masir permission for something it needs. Run masir logs to see what."},
		{errors.New("open /usr/local/bin/masir.new: permission denied"),
			"Administrator permission is required."},
		{status.Error(codes.FailedPrecondition, "start xray: resolvconf did not apply 10.10.20.1 to any resolver (resolvconf=NO?)"),
			"This system's resolvconf settings keep Masir from handling DNS. Check /etc/resolvconf.conf."},
		{status.Error(codes.FailedPrecondition, "app/proxyman/inbound: failed to start proxy > default route not found"),
			"This computer isn't connected to a network. Connect it, then try again."},
		{status.Error(codes.FailedPrecondition, "set up the tunnel: the tunnel needs a second routing table: add net.fibs=2"),
			"The tunnel needs a second routing table. Add net.fibs=2 to /boot/loader.conf and restart."},
		{status.Error(codes.FailedPrecondition, "an update is already running; pause or stop it first"),
			"An update is already running. Pause or stop it first."},
	} {
		fallback := "try again"
		if tc.want == "Try installing the update again." {
			fallback = "try installing the update again"
		}
		if got := Hint(tc.err, fallback); got != tc.want {
			t.Errorf("Hint(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestHintVerificationAndRetryability(t *testing.T) {
	badSignature := status.Error(codes.PermissionDenied, "the release's signature doesn't match")
	if got := Hint(badSignature, "fallback"); !strings.Contains(got, "couldn't verify the update") {
		t.Fatalf("bad signature hint = %q", got)
	}
	hashMismatch := status.Error(codes.PermissionDenied, "component hash mismatch")
	if got := Hint(hashMismatch, "fallback"); !strings.Contains(got, "couldn't verify the update") {
		t.Fatalf("hash mismatch hint = %q", got)
	}
	saveFailure := errors.New(`couldn't save the updated subscription: open /cfg: permission denied`)
	if got := Hint(saveFailure, "check the subscription link and try again"); !strings.Contains(got, "couldn't save them") {
		t.Fatalf("save failure hint = %q", got)
	}
	refresh := RefreshHint(saveFailure, true)
	if strings.Contains(strings.ToLower(refresh), "link") || !strings.Contains(refresh, "couldn't save") {
		t.Fatalf("refresh hint = %q", refresh)
	}
	cert := errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")
	if got := Hint(cert, "fallback"); !strings.Contains(got, "secure connection") || strings.Contains(got, "clock") {
		t.Fatalf("certificate hint = %q", got)
	}
}
