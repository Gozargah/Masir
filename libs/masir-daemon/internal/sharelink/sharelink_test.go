package sharelink

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Codec {
	t.Helper()
	c, err := Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestCodec(t *testing.T) {
	c := open(t)
	const link = "vless://11111111-2222-3333-4444-555555555555@example.com:443?path=%2Fws&type=ws&security=tls&sni=example.com&encryption=none#%F0%9F%87%A9%F0%9F%87%AA%20Go"
	for range 50 { // the module reuses its memory between calls
		raw, err := c.Parse(t.Context(), link)
		if err != nil || !strings.Contains(string(raw), `"tag":"🇩🇪 Go"`) {
			t.Fatalf("parse = %s, %v", raw, err)
		}
		if got, err := c.Generate(t.Context(), raw); err != nil || got != link {
			t.Fatalf("generate = %s, %v", got, err)
		}
	}
	for _, bad := range []string{"", "tuic://x", "vless://", "vless://%zz@a:b", "vmess://e30", "\x00", strings.Repeat("a", maxInput+1)} {
		if _, err := c.Parse(t.Context(), bad); !errors.As(err, new(*RefusedError)) {
			t.Errorf("%.20q: %v", bad, err)
		}
	}
	if _, err := c.Parse(t.Context(), link); err != nil {
		t.Fatalf("after refusals: %v", err)
	}
}

func TestCodecStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	c, err := Open(ctx)
	if err != nil {
		t.Skip("too slow to start in time:", err)
	}
	defer c.Close()
	for start := time.Now(); time.Since(start) < 5*time.Second; {
		if _, err = c.Parse(ctx, "ss://"+strings.Repeat("a", 200_000)); err != nil && !errors.As(err, new(*RefusedError)) {
			return
		}
	}
	t.Fatal("the parser kept running")
}
