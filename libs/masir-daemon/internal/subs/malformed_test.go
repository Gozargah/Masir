package subs

import (
	"os"
	"testing"
)

// One bad link from a provider must be skipped, not take the daemon down. The guard is in
// patches/xray-client-backports.patch, so stock Xray would panic here.
func TestMalformedEncryptionLinkIsSkipped(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
	const link = "vless://00112233-4455-6677-8899-aabbccddeeff@example.com:443?type=tcp&security=tls&sni=example.com&encryption="
	configs, skipped, err := parse([]byte(link + "mlkem768x25519plus.native.0rtt.a#bad\n" + link + "none#good\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1 || configs[0].Name != "good" || skipped.count != 1 {
		t.Fatalf("configs = %+v, skipped = %+v; want only the good one kept", configs, skipped)
	}
}
