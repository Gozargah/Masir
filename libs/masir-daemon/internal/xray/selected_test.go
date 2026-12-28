package xray

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	corenet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
)

// answering starts a server that sends name to whoever connects.
func answering(t *testing.T, name string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, name)
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// The selected server is used even in Direct mode with a rule that sends everything
// direct, and nothing is dialed once no server is selected.
func TestSelectedNeverGoesDirect(t *testing.T) {
	direct, proxied := answering(t, "direct"), answering(t, "proxied")
	outs := baseOutbounds + fmt.Sprintf(`,{"tag":"proxy","protocol":"freedom","settings":{"redirect":%q}}`, proxied)
	all := `{"ruleTag":"all","network":"tcp,udp","outboundTag":"direct"}`
	selected := `{"ruleTag":"masir-selected","inboundTag":["masir-selected"],"outboundTag":"proxy"}`
	c := startCore(t, profile(t, "", outs, selected+","+all))
	s := Selected{Core: c}

	read := func(dial func(context.Context, string, string) (net.Conn, error)) string {
		t.Helper()
		conn, err := dial(context.Background(), "tcp", direct)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		done := make(chan string, 1)
		go func() { b := make([]byte, 16); n, _ := conn.Read(b); done <- string(b[:n]) }()
		select {
		case got := <-done:
			return got
		case <-time.After(5 * time.Second):
			t.Fatal("no answer")
			return ""
		}
	}
	if got := read(c.Dial); got != "direct" {
		t.Fatalf("Core.Dial reached %q, want direct", got)
	}
	if got := read(s.Dial); got != "proxied" {
		t.Fatalf("Selected.Dial reached %q, want proxied", got)
	}

	apply(t, c, profile(t, "", outs, all))
	if s.Running() {
		t.Fatal("running without a selected server")
	}
	if _, err := s.Dial(context.Background(), "tcp", direct); !errors.Is(err, ErrNoSelection) {
		t.Fatalf("dial without a selection = %v", err)
	}
}

// A provider's own rules may send a destination direct. Masir's requests that have to
// stay private take the provider's server instead, or fail when it has none.
func TestSelectedIgnoresAProvidersDirectRule(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
	direct, proxied := answering(t, "direct"), answering(t, "proxied")
	outs := baseOutbounds + fmt.Sprintf(`,{"tag":"p/direct","protocol":"freedom"},{"tag":"p/server","protocol":"freedom","settings":{"redirect":%q}}`, proxied)
	start := func(ruleTag, server string) *Core {
		p, err := ParseProfile([]byte(fmt.Sprintf(`{"outbounds":[%s],
			"routing":{"rules":[
				{"ruleTag":%q,"inboundTag":["masir-selected"],"outboundTag":"masir-profile-route/p/"},
				{"ruleTag":"all","network":"tcp,udp","outboundTag":"masir-profile-route/p/"}]},
			"masirProfileRoutes":{"masir-profile-route/p/":{
				"routing":{"rules":[{"network":"tcp,udp","outboundTag":"p/direct"}]},
				"firstOutbound":"p/server","firstServer":%q,"direct":{"p/direct":true}}}}`, outs, ruleTag, server)))
		if err != nil {
			t.Fatal(err)
		}
		return startCore(t, p)
	}
	read := func(conn net.Conn, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		b, _ := io.ReadAll(conn)
		return string(b)
	}
	ctx := context.Background()
	asSelected := func(c *Core) (net.Conn, error) {
		dest, err := corenet.ParseDestination("tcp:" + direct)
		if err != nil {
			t.Fatal(err)
		}
		return core.Dial(session.ContextWithInbound(ctx, &session.Inbound{Tag: SelectedInboundTag}), c.inst.Instance, dest)
	}
	for _, ruleTag := range []string{SelectedInboundTag, DNSUpstreamRuleTag} {
		c := start(ruleTag, "p/server")
		if got := read(asSelected(c)); got != "proxied" {
			t.Errorf("%s reached %q, want proxied", ruleTag, got)
		}
		if got := read(c.Dial(ctx, "tcp", direct)); got != "direct" {
			t.Errorf("ordinary traffic reached %q, want the provider's direct rule", got)
		}
	}
	if got := read(asSelected(start(SelectedInboundTag, ""))); got != "" {
		t.Errorf("without a server it reached %q, want nothing", got)
	}
}
