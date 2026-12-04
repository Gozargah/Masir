package xray

import (
	"context"
	"strings"

	"github.com/xtls/xray-core/features/stats"
)

// Inbounds the daemon adds for itself; their bytes aren't an app's traffic.
var internalInbounds = map[string]bool{
	apiInboundTag:   true,
	"dns-bootstrap": true,
}

// Traffic is the bytes the apps on this machine have sent (Up) and received (Down)
// through Xray's inbounds since Xray started.
type Traffic struct{ Up, Down uint64 }

// cutCounter parses "<prefix>>>><tag>>>>traffic>>><dir>" with zero allocations.
func cutCounter(name string) (kind, tag, dir string, ok bool) {
	var rest string
	kind, rest, ok = strings.Cut(name, ">>>")
	if !ok {
		return "", "", "", false
	}
	tag, rest, ok = strings.Cut(rest, ">>>")
	if !ok {
		return "", "", "", false
	}
	metric, dir, ok := strings.Cut(rest, ">>>")
	if !ok || metric != "traffic" {
		return "", "", "", false
	}
	return kind, tag, dir, true
}

// Traffic reads the counters. ok is false while Xray isn't running.
func (c *Core) Traffic(ctx context.Context) (t Traffic, ok bool, err error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	mgr := c.stats
	if mgr == nil {
		return Traffic{}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return Traffic{}, false, err
	}
	mgr.VisitCounters(func(name string, counter stats.Counter) bool {
		if ctx.Err() != nil {
			return false
		}
		kind, tag, dir, matched := cutCounter(name)
		if !matched || kind != "inbound" || internalInbounds[tag] {
			return true
		}
		v := counter.Value()
		if v < 0 {
			return true
		}
		switch dir {
		case "uplink":
			t.Up += uint64(v)
		case "downlink":
			t.Down += uint64(v)
		}
		return true
	})
	if err := ctx.Err(); err != nil {
		return Traffic{}, false, err
	}
	return t, true, nil
}

// sumTraffic adds up the per-inbound counters, named like "inbound>>>tun-in>>>traffic>>>uplink".
// For an inbound, uplink is what came in from the app and downlink what went back to it.
func sumTraffic(counters map[string]int64) Traffic {
	var t Traffic
	for name, v := range counters {
		kind, tag, dir, ok := cutCounter(name)
		if !ok || kind != "inbound" || internalInbounds[tag] || v < 0 {
			continue
		}
		switch dir {
		case "uplink":
			t.Up += uint64(v)
		case "downlink":
			t.Down += uint64(v)
		}
	}
	return t
}

// OutboundTraffic returns traffic per outbound tag since Xray started,
// the generation of the running instance, and whether Xray is currently running.
func (c *Core) OutboundTraffic(ctx context.Context) (map[string]Traffic, uint64, bool, error) {
	_, out, gen, ok, err := c.trafficSnapshot(ctx, false)
	return out, gen, ok, err
}

// TrafficSnapshot reads both inbound totals and per-outbound counters in a single
// stats traversal under one Core.mu read lock.
func (c *Core) TrafficSnapshot(ctx context.Context) (in Traffic, out map[string]Traffic, gen uint64, ok bool, err error) {
	return c.trafficSnapshot(ctx, true)
}

func (c *Core) trafficSnapshot(ctx context.Context, wantInbound bool) (in Traffic, out map[string]Traffic, gen uint64, ok bool, err error) {
	c.mu.RLock()
	mgr := c.stats
	gen = c.generation
	defer c.mu.RUnlock()
	if mgr == nil {
		return Traffic{}, nil, 0, false, nil
	}
	if err := ctx.Err(); err != nil {
		return Traffic{}, nil, 0, false, err
	}
	out = make(map[string]Traffic)
	mgr.VisitCounters(func(name string, counter stats.Counter) bool {
		if ctx.Err() != nil {
			return false
		}
		kind, tag, dir, matched := cutCounter(name)
		if !matched {
			return true
		}
		switch kind {
		case "outbound":
			v := counter.Value()
			if v < 0 {
				return true
			}
			t := out[tag]
			switch dir {
			case "uplink":
				t.Up += uint64(v)
			case "downlink":
				t.Down += uint64(v)
			}
			out[tag] = t
		case "inbound":
			if !wantInbound || internalInbounds[tag] {
				return true
			}
			v := counter.Value()
			if v < 0 {
				return true
			}
			switch dir {
			case "uplink":
				in.Up += uint64(v)
			case "downlink":
				in.Down += uint64(v)
			}
		}
		return true
	})
	if err := ctx.Err(); err != nil {
		return Traffic{}, nil, 0, false, err
	}
	return in, out, gen, true, nil
}

// parseOutboundTraffic groups the per-outbound counters by tag.
// Names look like "outbound>>>proxy>>>traffic>>>uplink".
func parseOutboundTraffic(counters map[string]int64) map[string]Traffic {
	out := make(map[string]Traffic)
	for name, v := range counters {
		kind, tag, dir, ok := cutCounter(name)
		if !ok || kind != "outbound" || v < 0 {
			continue
		}
		t := out[tag]
		switch dir {
		case "uplink":
			t.Up += uint64(v)
		case "downlink":
			t.Down += uint64(v)
		}
		out[tag] = t
	}
	return out
}
