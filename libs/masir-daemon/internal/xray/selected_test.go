package xray

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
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
