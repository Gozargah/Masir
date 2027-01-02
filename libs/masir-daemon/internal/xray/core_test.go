package xray

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	proxyman "github.com/xtls/xray-core/app/proxyman/outbound"
	"google.golang.org/protobuf/proto"
)

func TestBootstrapPreservesPolicy(t *testing.T) {
	p, err := ParseProfile([]byte(`{"policy":{"levels":{"0":{"connIdle":300,"bufferSize":10}},"system":{"custom":{"x":1},"statsInboundUplink":false}},"outbounds":[{"tag":"direct","protocol":"freedom"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Policy struct {
			Levels map[string]map[string]int  `json:"levels"`
			System map[string]json.RawMessage `json:"system"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Policy.Levels["0"]["connIdle"] != 300 || got.Policy.Levels["0"]["bufferSize"] != 10 || string(got.Policy.System["custom"]) != `{"x":1}` {
		t.Fatalf("policy entries lost: %s", raw)
	}
	for _, key := range []string{"statsInboundUplink", "statsInboundDownlink", "statsOutboundUplink", "statsOutboundDownlink"} {
		if string(got.Policy.System[key]) != "true" {
			t.Errorf("%s = %s, want true", key, got.Policy.System[key])
		}
	}
}

func TestBootstrapRejectsNonObjectPolicy(t *testing.T) {
	for _, policy := range []string{`[]`, `{"system":[]}`} {
		p, err := ParseProfile([]byte(`{"policy":` + policy + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.bootstrap(); err == nil {
			t.Errorf("bootstrap accepted policy %s", policy)
		}
	}
}

const baseOutbounds = `{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}`

func mustFreePort(t *testing.T) int {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func profile(t *testing.T, inbounds, outbounds, rules string) *Profile {
	t.Helper()
	p, err := ParseProfile([]byte(fmt.Sprintf(`{"inbounds":[%s],"outbounds":[%s],"routing":{"rules":[%s]}}`, inbounds, outbounds, rules)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// profileWithFallback is a config like compose builds: the catch-all points at a
// balancer whose selector is the outbound the fallback currently takes.
func profileWithFallback(t *testing.T, port int, target string) *Profile {
	t.Helper()
	outs := baseOutbounds + `,{"tag":"alt","protocol":"freedom"}`
	p, err := ParseProfile([]byte(fmt.Sprintf(
		`{"inbounds":[%s],"outbounds":[%s],"routing":{"balancers":[{"tag":"fb","selector":[%q]}],"rules":[{"ruleTag":"last","network":"tcp,udp","balancerTag":"fb"}]}}`,
		socks(port), outs, target)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func socks(port int) string {
	return fmt.Sprintf(`{"tag":"socks-in","listen":"127.0.0.1","port":%d,"protocol":"socks"}`, port)
}

func startCore(t *testing.T, p *Profile) *Core {
	t.Helper()
	c := New("")
	apply(t, c, p)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func apply(t *testing.T, c *Core, p *Profile) {
	t.Helper()
	if err := c.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

func wantRoute(t *testing.T, c *Core, domain, outbound string, matched bool) {
	t.Helper()
	res, err := c.TestRoute(context.Background(), RouteQuery{Domain: domain, Port: 443})
	if err != nil {
		t.Fatalf("TestRoute(%s): %v", domain, err)
	}
	if res.OutboundTag != outbound || res.Matched != matched {
		t.Fatalf("TestRoute(%s) = %+v, want {%s %v}", domain, res, outbound, matched)
	}
}

func listening(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func TestRuleChangesApplyLive(t *testing.T) {
	in := socks(mustFreePort(t))
	outs := baseOutbounds + `,{"tag":"alt","protocol":"freedom"}`
	c := startCore(t, profile(t, in, baseOutbounds, ""))
	inst := c.inst

	apply(t, c, profile(t, in, outs, ""))
	wantRoute(t, c, "example.com", "direct", false)

	r1 := `{"ruleTag":"r1","domain":["full:example.com"],"outboundTag":"alt"}`
	apply(t, c, profile(t, in, outs, r1))
	wantRoute(t, c, "example.com", "alt", true)
	wantRoute(t, c, "other.com", "direct", false)

	apply(t, c, profile(t, in, outs, `{"ruleTag":"r0","domain":["full:example.com"],"outboundTag":"block"},`+r1))
	wantRoute(t, c, "example.com", "block", true)

	apply(t, c, profile(t, in, outs, r1))
	wantRoute(t, c, "example.com", "alt", true)

	if c.inst != inst {
		t.Fatal("xray restarted; expected live changes")
	}
}

// A mode switch retargets the catch-all's balancer: no rule is touched and Xray keeps
// every connection it is carrying.
func TestFallbackSwitchAppliesLive(t *testing.T) {
	port := mustFreePort(t)
	c := startCore(t, profileWithFallback(t, port, "direct"))
	inst := c.inst
	wantRoute(t, c, "example.com", "direct", true)

	apply(t, c, profileWithFallback(t, port, "alt"))
	wantRoute(t, c, "example.com", "alt", true)

	apply(t, c, profileWithFallback(t, port, "direct"))
	wantRoute(t, c, "example.com", "direct", true)

	if c.inst != inst {
		t.Fatal("xray restarted; a mode switch must not rebuild it")
	}
}

func TestInboundChangesApplyLive(t *testing.T) {
	in := socks(mustFreePort(t))
	c := startCore(t, profile(t, in, baseOutbounds, ""))
	inst := c.inst
	port, port2 := mustFreePort(t), mustFreePort(t)
	extra := func(p int) string {
		return fmt.Sprintf(`,{"tag":"socks-2","listen":"127.0.0.1","port":%d,"protocol":"socks"}`, p)
	}

	apply(t, c, profile(t, in+extra(port), baseOutbounds, ""))
	if !listening(port) {
		t.Fatal("added inbound is not listening")
	}
	apply(t, c, profile(t, in+extra(port2), baseOutbounds, ""))
	if listening(port) || !listening(port2) {
		t.Fatal("changed inbound did not move ports")
	}
	apply(t, c, profile(t, in, baseOutbounds, ""))
	if listening(port2) {
		t.Fatal("removed inbound still listening")
	}

	if c.inst != inst {
		t.Fatal("xray restarted; expected live changes")
	}
}

func TestApplyFailureRestoresPrevious(t *testing.T) {
	in := socks(mustFreePort(t))
	c := startCore(t, profile(t, in, baseOutbounds, ""))
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	clash := fmt.Sprintf(`,{"tag":"clash","listen":"127.0.0.1","port":%d,"protocol":"socks"}`, busy.Addr().(*net.TCPAddr).Port)

	if err := c.Apply(context.Background(), profile(t, in+clash, baseOutbounds, "")); err == nil {
		t.Fatal("expected apply to fail on a busy port")
	}
	if !c.Running() || len(c.cur.inbounds) != 1 {
		t.Fatal("previous profile was not restored")
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	p, err := ParseProfile([]byte(`{
		"log": {"loglevel":"warning"},
		"inbounds":  [{"tag":"in","port":1080,"protocol":"socks"}],
		"outbounds": [{"tag":"direct","protocol":"freedom"}],
		"routing":   {"domainStrategy":"AsIs","balancers":[{"tag":"fb","selector":["direct"]}],
		              "rules":[{"domain":["full:a.com"],"outboundTag":"direct"},{"network":"tcp,udp","balancerTag":"fb"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(apiInboundTag)) || bytes.Contains(raw, []byte(`"api"`)) {
		t.Fatalf("daemon plumbing leaked into xray.json:\n%s", raw)
	}
	back, err := ParseProfile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if back.needsRestart(p) || !sameItems(back.inbounds, p.inbounds) ||
		!sameItems(back.outbounds, p.outbounds) || !sameItems(back.rules, p.rules) ||
		back.fallback != p.fallback {
		t.Fatalf("round trip changed the profile:\n%s", raw)
	}
}

func TestCommonPrefix(t *testing.T) {
	mk := func(tag, out string) item {
		return item{Tag: tag, JSON: marshal(map[string]any{"ruleTag": tag, "outboundTag": out})}
	}
	cases := []struct {
		name string
		a, b []item
		want int
	}{
		{"same", []item{mk("a", "x"), mk("b", "y")}, []item{mk("a", "x"), mk("b", "y")}, 2},
		{"empty", nil, []item{mk("a", "x")}, 0},
		{"last changed", []item{mk("a", "x"), mk("b", "y")}, []item{mk("a", "x"), mk("b", "z")}, 1},
		{"middle changed", []item{mk("a", "x"), mk("b", "y"), mk("c", "z")}, []item{mk("a", "x"), mk("b", "q"), mk("c", "z")}, 1},
		{"inserted", []item{mk("a", "x"), mk("c", "z")}, []item{mk("a", "x"), mk("b", "y"), mk("c", "z")}, 1},
	}
	for _, c := range cases {
		if got := commonPrefix(c.a, c.b); got != c.want {
			t.Errorf("%s: commonPrefix = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestTestRouteWhenStopped(t *testing.T) {
	if _, err := New("").TestRoute(context.Background(), RouteQuery{Domain: "a.com"}); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v, want ErrNotRunning", err)
	}
}

func TestOutboundReplaceAndRemoveApplyLive(t *testing.T) {
	c := startCore(t, profile(t, "", baseOutbounds, ""))
	inst := c.inst
	for _, protocol := range []string{"freedom", "blackhole"} {
		apply(t, c, profile(t, "", baseOutbounds+fmt.Sprintf(`,{"tag":"extra","protocol":%q}`, protocol), ""))
		handler := c.inst.Outbound.GetHandler("extra")
		want, err := buildOutbound(json.RawMessage(fmt.Sprintf(`{"tag":"extra","protocol":%q}`, protocol)))
		if err != nil {
			t.Fatal(err)
		}
		if handler == nil || !proto.Equal(handler.ProxySettings(), want.ProxySettings) {
			t.Fatalf("extra handler: %v", handler)
		}
	}
	apply(t, c, profile(t, "", baseOutbounds, ""))
	if c.inst.Outbound.GetHandler("extra") != nil || c.inst != inst {
		t.Fatal("outbound removal failed or restarted instance")
	}
}

func TestCancelledApplyPreservesInstance(t *testing.T) {
	p := profile(t, "", baseOutbounds, "")
	c := startCore(t, p)
	inst := c.inst
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Apply(ctx, profile(t, "", baseOutbounds+`,{"tag":"extra","protocol":"freedom"}`, "")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply: %v", err)
	}
	if c.inst != inst || c.cur != p {
		t.Fatal("cancelled apply changed running profile")
	}
}

// leavingDNS is a system DNS during whose work the caller gives up.
type leavingDNS struct {
	leave context.CancelFunc
	done  error // what the work after that would have been told
}

func (d *leavingDNS) before(*Profile) error { d.leave(); return nil }
func (d *leavingDNS) after(ctx context.Context, _ *Profile) error {
	d.done = ctx.Err()
	return d.done
}
func (d *leavingDNS) close() error { return nil }

func TestAnApplyUnderWayFinishesThoughItsCallerLeft(t *testing.T) {
	p := profile(t, "", baseOutbounds, "")
	c := startCore(t, p)
	inst := c.inst
	ctx, leave := context.WithCancel(context.Background())
	dns := &leavingDNS{leave: leave}
	c.systemDNS = dns
	next := profile(t, "", baseOutbounds+`,{"tag":"extra","protocol":"freedom"}`, `{"ruleTag":"r1","domain":["full:example.com"],"outboundTag":"extra"}`)
	if err := c.Apply(ctx, next); err != nil || dns.done != nil {
		t.Fatalf("Apply: %v, DNS: %v", err, dns.done)
	}
	if c.cur != next || c.inst.Outbound.GetHandler("extra") == nil {
		t.Fatal("the change wasn't finished")
	}
	if c.inst != inst {
		t.Fatal("Xray was restarted, which drops every connection")
	}
}

func TestBootstrapHasNoControlAPI(t *testing.T) {
	p, err := ParseProfile([]byte(`{"api":{"tag":"masir-api","services":["HandlerService"]},"outbounds":[{"tag":"direct","protocol":"freedom"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"api"`)) || bytes.Contains(raw, []byte(apiInboundTag)) {
		t.Fatalf("control API in bootstrap: %s", raw)
	}
}

func TestFailedLiveOutboundAndRuleRestorePrevious(t *testing.T) {
	for _, kind := range []string{"outbound", "rule"} {
		t.Run(kind, func(t *testing.T) {
			rule := `{"ruleTag":"r1","domain":["full:example.com"],"outboundTag":"block"}`
			previous := profile(t, "", baseOutbounds+`,{"tag":"extra","protocol":"freedom"}`, rule)
			c := startCore(t, previous)
			var bad *Profile
			if kind == "outbound" {
				bad = profile(t, "", baseOutbounds+`,{"tag":"extra","protocol":"unknown-protocol"}`, rule)
			} else {
				bad = profile(t, "", baseOutbounds, `{"ruleTag":"bad","network":"tcp"}`)
			}
			if err := c.Apply(context.Background(), bad); err == nil {
				t.Fatal("accepted invalid live change")
			}
			if !c.Running() || c.cur != previous || c.inst.Outbound.GetHandler("extra") == nil {
				t.Fatal("previous profile not restored")
			}
			wantRoute(t, c, "example.com", "block", true)
		})
	}
}

// Changing the selected server replaces its outbound. What is open keeps the old one.
func TestReplacedOutboundKeepsItsConnections(t *testing.T) {
	target := echoServer(t)
	outs := func(redirect string) string {
		return baseOutbounds + fmt.Sprintf(`,{"tag":"proxy","protocol":"freedom","settings":{"redirect":%q}}`, redirect)
	}
	rule := `{"ruleTag":"all","network":"tcp","outboundTag":"proxy"}`
	c := startCore(t, profile(t, "", outs(target), rule))
	conn, err := c.Dial(context.Background(), "tcp", "192.0.2.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exchange(t, conn, "before")
	apply(t, c, profile(t, "", outs("127.0.0.1:1"), rule))
	exchange(t, conn, "after its outbound was replaced")
	time.Sleep(1500 * time.Millisecond) // a removed handler closes once it is idle
	exchange(t, conn, "a while after its outbound was replaced")
}

// A retired outbound leaves after a grace period, whether or not something still uses it.
func TestRetiredOutboundKeepsItsConnections(t *testing.T) {
	needsPatchedXray(t)
	outs := baseOutbounds + fmt.Sprintf(`,{"tag":"sub-a","protocol":"freedom","settings":{"redirect":%q}}`, echoServer(t))
	c := startCore(t, profile(t, "", outs, `{"ruleTag":"all","network":"tcp","outboundTag":"sub-a"}`))
	conn, err := c.Dial(context.Background(), "tcp", "192.0.2.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exchange(t, conn, "before")
	handler := c.inst.Outbound.GetHandler("sub-a").(*proxyman.Handler)
	apply(t, c, profile(t, "", baseOutbounds, ""))
	c.mu.Lock()
	r := c.retired["sub-a"]
	r.expires = time.Now()
	c.retired["sub-a"] = r
	c.reapRetired()
	c.mu.Unlock()
	if c.inst.Outbound.GetHandler("sub-a") != nil {
		t.Fatal("the outbound is still there")
	}
	time.Sleep(1500 * time.Millisecond)
	exchange(t, conn, "after the grace period")
	conn.Close()
	select {
	case <-handler.Ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the outbound was never closed")
	}
}

// Adding the first rule turns sniffing on, which replaces the proxy port's inbound.
func TestReplacedInboundKeepsItsConnections(t *testing.T) {
	needsPatchedXray(t)
	port := mustFreePort(t)
	in := func(extra string) string {
		return fmt.Sprintf(`{"tag":"mixed-in","listen":"127.0.0.1","port":%d,"protocol":"mixed"%s}`, port, extra)
	}
	c := startCore(t, profile(t, in(""), baseOutbounds, ""))
	target := echoServer(t)
	connect := func() net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		fmt.Fprintf(conn, "CONNECT %[1]s HTTP/1.1\r\nHost: %[1]s\r\n\r\n", target)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT = %v, %v", resp, err)
		}
		return conn
	}
	conn := connect()
	exchange(t, conn, "before")
	apply(t, c, profile(t, in(`,"sniffing":{"enabled":true,"destOverride":["http"]}`), baseOutbounds, ""))
	time.Sleep(1500 * time.Millisecond)
	exchange(t, conn, "after its inbound was replaced")
	exchange(t, connect(), "through the new inbound")
}

func needsPatchedXray(t *testing.T) {
	t.Helper()
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
}

func echoServer(t *testing.T) string {
	t.Helper()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	return echo.Addr().String()
}

func exchange(t *testing.T, conn net.Conn, when string) {
	t.Helper()
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
	got := make(chan error, 1)
	go func() { _, err := io.ReadFull(conn, make([]byte, 4)); got <- err }()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no answer", when)
	}
}
