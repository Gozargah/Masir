package xray

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A rule can pin one plain server, whose tag names no revision of it. Its counters must
// leave as a replaced profile's do, and only once nothing counts on them any more.
func TestPinnedOutboundLeavesNoCounters(t *testing.T) {
	needsPatchedXray(t)
	ctx := context.Background()
	const tag = "sub-s1-c1"
	pinned := func(target string) *Profile {
		return profile(t, "", baseOutbounds+fmt.Sprintf(`,{"tag":%q,"protocol":"freedom","settings":{"redirect":%q}}`, tag, target),
			fmt.Sprintf(`{"ruleTag":"all","network":"tcp","outboundTag":%q}`, tag))
	}
	c := startCore(t, pinned(echoServer(t)))
	open, err := c.Dial(ctx, "tcp", "192.0.2.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	exchange(t, open, "before")

	// The connection stays on the outbound that a change of the server's settings
	// replaced, and counts under the same tag as the new one, which has none.
	apply(t, c, pinned(echoServer(t)))
	apply(t, c, profile(t, "", baseOutbounds, ""))
	c.mu.Lock()
	r := c.retired[tag]
	r.expires = time.Now()
	c.retired[tag] = r
	c.reapRetired()
	c.mu.Unlock()

	// forget reads the counters as the daemon does, for up to d or until some are forgotten.
	forget := func(d time.Duration) (forgotten []string) {
		t.Helper()
		for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			read, gen, ok, err := c.OutboundTraffic(ctx)
			if err != nil || !ok {
				t.Fatalf("outbound stats: ok=%v err=%v", ok, err)
			}
			if forgotten = c.ForgetCounters(gen, read); len(forgotten) > 0 {
				return forgotten
			}
		}
		return nil
	}
	if got := forget(retiredOutboundCheck + 2*time.Second); got != nil {
		t.Fatalf("forgot %v with a connection open", got)
	}
	exchange(t, open, "after its outbound left")
	read, _, _, _ := c.OutboundTraffic(ctx)
	if got := read[tag]; got != (Traffic{Up: 8, Down: 8}) {
		t.Fatalf("traffic = %+v, want both exchanges", got)
	}

	open.Close()
	if got := forget(10 * time.Second); len(got) == 0 || got[0] != tag {
		t.Fatalf("forgot %v after the last connection ended, want %s", got, tag)
	}
	if read, _, _, _ = c.OutboundTraffic(ctx); read[tag] != (Traffic{}) {
		t.Fatalf("the counters are still there: %+v", read[tag])
	}
	if len(c.spent) != 0 || len(c.inst.leaving) != 0 {
		t.Fatalf("still tracked: %v, %v", c.spent, c.inst.leaving)
	}
}
