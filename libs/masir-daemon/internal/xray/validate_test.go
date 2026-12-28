package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/proxy"
	"github.com/xtls/xray-core/proxy/loopback"
	"google.golang.org/protobuf/proto"
)

const testWireGuardKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE="

func wireguardOut(tag, extra string) string {
	return fmt.Sprintf(`{"tag":%q,"protocol":"wireguard","settings":{"secretKey":%q,"noKernelTun":true%s}}`, tag, testWireGuardKey, extra)
}

const testPeers = `,"peers":[{"publicKey":"` + testWireGuardKey + `","endpoint":"127.0.0.1:9"}]`

func xhttpOut(network, settings string) string {
	return fmt.Sprintf(`{"tag":"x","protocol":"vless","settings":{"address":"127.0.0.1","port":9,"id":"b831381d-6324-4d53-ad4f-8cda48b30811","encryption":"none"},"streamSettings":{"network":%q,"xhttpSettings":%s}}`, network, settings)
}

// Each refused value made Xray panic, or fail every start, after it had built the config.
func TestValidateOutboundRefusesWhatXrayCannotRun(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"wireguard", wireguardOut("w", testPeers), true},
		{"wireguard addresses", wireguardOut("w", testPeers+`,"address":["10.0.0.2/32","fd00::2"],"remoteDNS":["1.1.1.1","2606:4700::1"]`), true},
		{"wireguard DNS name", wireguardOut("w", testPeers+`,"remoteDNS":["dns.example.com"]`), false},
		{"wireguard bad prefix", wireguardOut("w", testPeers+`,"address":["10.0.0.2/99"]`), false},
		{"wireguard address name", wireguardOut("w", testPeers+`,"address":["10.0.0.2","host"]`), false},
		{"wireguard null peer", wireguardOut("w", `,"peers":[null]`), false},
		{"xhttp", xhttpOut("xhttp", `{"mode":"packet-up","scMaxEachPostBytes":"1000-2000"}`), true},
		{"xhttp negative post size", xhttpOut("xhttp", `{"mode":"packet-up","scMaxEachPostBytes":-1}`), false},
		{"xhttp zero in post size", xhttpOut("xhttp", `{"mode":"packet-up","scMaxEachPostBytes":"0-5"}`), false},
		{"xhttp download", xhttpOut("xhttp", `{"downloadSettings":{"address":"example.com","port":443,"network":"xhttp"}}`), true},
		{"xhttp download post size", xhttpOut("xhttp", `{"downloadSettings":{"address":"example.com","port":443,"network":"xhttp","xhttpSettings":{"scMaxEachPostBytes":-1}}}`), false},
		{"xhttp download without address", xhttpOut("xhttp", `{"downloadSettings":{"port":443,"network":"xhttp"}}`), false},
		{"xhttp download without network", xhttpOut("xhttp", `{"downloadSettings":{"address":"example.com","port":443}}`), false},
		{"xhttp download over websocket", xhttpOut("xhttp", `{"downloadSettings":{"address":"example.com","port":443,"network":"ws"}}`), false},
		{"xhttp download in extra", xhttpOut("xhttp", `{"extra":{"downloadSettings":{"network":"xhttp"}}}`), false},
		{"unused xhttp settings", xhttpOut("raw", `{"downloadSettings":{"network":"xhttp"}}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateOutbound(json.RawMessage(tc.raw)); (err == nil) != tc.ok {
				t.Fatalf("ValidateOutbound = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// A WireGuard server is refused exactly when Xray can't start with it: one it runs must
// never be refused, since that would take the rest of its profile with it.
func TestWireGuardPeersAreCheckedAsXrayDoes(t *testing.T) {
	const key, endpoint = `"publicKey":"` + testWireGuardKey + `"`, `"endpoint":"127.0.0.1:9"`
	for name, tc := range map[string]struct {
		peers string
		ok    bool
	}{
		"none":              {``, false},
		"null":              {`,"peers":null`, false},
		"empty":             {`,"peers":[]`, false},
		"no key":            {`,"peers":[{` + endpoint + `}]`, false},
		"empty key":         {`,"peers":[{"publicKey":"",` + endpoint + `}]`, false},
		"no endpoint":       {`,"peers":[{` + key + `}]`, false},
		"second incomplete": {`,"peers":[{` + key + `,` + endpoint + `},{` + key + `}]`, false},
		"complete":          {`,"peers":[{` + key + `,` + endpoint + `}]`, true},
		"two":               {`,"peers":[{` + key + `,` + endpoint + `},{` + key + `,"endpoint":"127.0.0.1:10"}]`, true},
		"key as hex":        {`,"peers":[{"publicKey":"` + strings.Repeat("0a", 32) + `",` + endpoint + `}]`, true},
		"endpoint name":     {`,"peers":[{` + key + `,"endpoint":"wg.example.com:51820"}]`, true},
		"endpoint IPv6":     {`,"peers":[{` + key + `,"endpoint":"[::1]:51820"}]`, true},
		"every option":      {`,"peers":[{` + key + `,` + endpoint + `,"preSharedKey":"` + testWireGuardKey + `","keepAlive":25,"allowedIPs":["0.0.0.0/0"]}],"reserved":[1,2,3],"mtu":1280`, true},
		"no allowed IPs":    {`,"peers":[{` + key + `,` + endpoint + `,"allowedIPs":[]}]`, true},
	} {
		t.Run(name, func(t *testing.T) {
			out := wireguardOut("w", tc.peers)
			c := New("")
			defer c.Close()
			if err := c.Apply(context.Background(), profile(t, "", baseOutbounds+","+out, "")); (err == nil) != tc.ok {
				t.Fatalf("setup: Xray started with %v, want ok %v", err, tc.ok)
			}
			if err := ValidateOutbound(json.RawMessage(out)); (err == nil) != tc.ok {
				t.Fatalf("ValidateOutbound = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// panicOutbound makes the loopback outbound's constructor panic, as WireGuard's did for a
// DNS server that isn't an address.
func panicOutbound(t *testing.T) string {
	t.Helper()
	name := serial.GetMessageType((*loopback.Config)(nil))
	orig := core.ProxyOutbounds[name]
	broken := orig
	broken.Build = func(context.Context, proto.Message) (proxy.Outbound, error) { panic("bad value") }
	core.ProxyOutbounds[name] = broken
	t.Cleanup(func() { core.ProxyOutbounds[name] = orig })
	return `{"tag":"broken","protocol":"loopback","settings":{"inboundTag":"x"}}`
}

func TestApplySurvivesAPanicInXray(t *testing.T) {
	broken := panicOutbound(t)
	port := mustFreePort(t)
	good := profile(t, socks(port), baseOutbounds, "")
	for name, bad := range map[string]*Profile{
		"live":    profile(t, socks(port), baseOutbounds+","+broken, ""),
		"restart": profile(t, socks(port), broken+","+baseOutbounds, ""), // another first outbound
		"build":   profile(t, socks(port), wireguardOut("w", `,"peers":[null]`)+","+baseOutbounds, ""),
	} {
		t.Run(name, func(t *testing.T) {
			c := startCore(t, good)
			if err := c.Apply(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "panicked") {
				t.Fatalf("Apply = %v, want the panic as an error", err)
			}
			if !c.Running() || c.cur != good || !listening(port) {
				t.Fatal("the previous profile wasn't restored")
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			// Nothing half built may keep the port.
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				t.Fatal(err)
			}
			l.Close()
		})
	}
	c := New("")
	defer c.Close()
	if err := c.Prepare(profile(t, socks(port), baseOutbounds+","+broken, "")); err == nil {
		t.Fatal("Prepare built a broken outbound")
	}
}
