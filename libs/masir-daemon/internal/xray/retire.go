package xray

import (
	"slices"
	"strings"
	"time"
)

const (
	retiredOutboundGrace = 2 * time.Minute
	retiredOutboundCheck = 2 * time.Second
	maxRetiredOutbounds  = 256
)

type retiredOutbound struct {
	item    item
	expires time.Time
}

// Keep superseded subscription handlers addressable during the grace period.
// An existing connection can still dispatch through its provider's dial chain.
// Callers adding multiple retired outbounds in a batch should call retireOutboundDeferred
// and reapRetired once after the loop.
func (c *Core) retireOutboundDeferred(o item) {
	if c.retired == nil {
		c.retired = make(map[string]retiredOutbound)
	}
	c.retired[o.Tag] = retiredOutbound{item: o, expires: time.Now().Add(retiredOutboundGrace)}
}

func (c *Core) retireOutbound(o item) {
	c.retireOutboundDeferred(o)
	c.reapRetired()
}

func (c *Core) reapRetired() bool {
	if c.retireTimer != nil {
		c.retireTimer.Stop()
		c.retireTimer = nil
	}
	tags := make([]string, 0, len(c.retired))
	for tag := range c.retired {
		tags = append(tags, tag)
	}
	slices.SortFunc(tags, func(a, b string) int {
		return c.retired[a].expires.Compare(c.retired[b].expires)
	})
	reaped := false
	var nextCheck time.Duration
	for _, tag := range tags {
		delay := time.Until(c.retired[tag].expires)
		group := strings.SplitN(tag, "/", 5)
		canRelease := false
		if len(group) == 5 && delay < retiredOutboundGrace-retiredOutboundCheck {
			counter := c.inst.Stats.GetCounter("masir-active-flows>>>" + strings.Join(group[:4], "/"))
			canRelease = counter != nil && counter.Value() == 0
		}
		if delay > 0 && len(c.retired) <= maxRetiredOutbounds && !canRelease {
			wait := min(delay, retiredOutboundCheck)
			if nextCheck == 0 || wait < nextCheck {
				nextCheck = wait
			}
			continue
		}
		c.inst.removeOutbound(tag)
		delete(c.retired, tag)
		c.markSpent(tag)
		reaped = true
	}
	if nextCheck > 0 {
		generation := c.generation
		c.retireTimer = time.AfterFunc(nextCheck, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.inst != nil && c.generation == generation {
				if c.reapRetired() {
					_ = c.refreshBootstrapDNS(c.cur, nil)
				}
			}
		})
	}
	return reaped
}

// markSpent leaves the counters of a removed profile outbound to ForgetCounters.
func (c *Core) markSpent(tag string) {
	if c.spent == nil {
		c.spent = make(map[string]time.Time)
	}
	c.spent[tag] = time.Time{}
}

// ForgetCounters unregisters the counters of outbounds that are gone, and returns the tags
// they were read under. A profile's tags carry a digest of it, so a provider that keeps
// changing its list would leave dead ones behind at every refresh. So would each server
// that a rule no longer pins.
//
// read is what the caller took from TrafficSnapshot in generation gen. Counters go only once
// they were read in full with no connection open, and again a while later: a connection
// writes its last bytes just after it ends, and none may be lost.
func (c *Core) ForgetCounters(gen uint64, read map[string]Traffic) []string {
	c.mu.RLock()
	none := len(c.spent) == 0
	c.mu.RUnlock()
	if none { // almost always; a waiting writer would hold up every reader
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inst == nil || c.generation != gen {
		return nil
	}
	var forgotten []string
	groups := map[string]bool{}
	for tag, idleSince := range c.spent {
		group := profileFlows(tag)
		names := []string{tag, "masir-flow/" + tag}
		flows := c.inst.Stats.GetCounter(group)
		if flows != nil && flows.Value() != 0 || !c.inst.drained(tag) ||
			slices.ContainsFunc(names, func(name string) bool { return c.outboundCounters(name) != read[name] }) {
			c.spent[tag] = time.Time{}
			continue
		}
		if idleSince.IsZero() {
			c.spent[tag] = time.Now()
			continue
		}
		if time.Since(idleSince) < retiredOutboundCheck {
			continue
		}
		for _, name := range names {
			_ = c.inst.Stats.UnregisterCounter("outbound>>>" + name + ">>>traffic>>>uplink")
			_ = c.inst.Stats.UnregisterCounter("outbound>>>" + name + ">>>traffic>>>downlink")
		}
		delete(c.spent, tag)
		delete(c.inst.leaving, tag)
		forgotten = append(forgotten, names...)
		groups[group] = true
	}
	if len(groups) == 0 {
		return nil
	}
	// The outbounds of a profile share one count of its connections.
	for _, o := range c.cur.outbounds {
		delete(groups, profileFlows(o.Tag))
	}
	for tag := range c.retired {
		delete(groups, profileFlows(tag))
	}
	for tag := range c.spent {
		delete(groups, profileFlows(tag))
	}
	for group := range groups {
		_ = c.inst.Stats.UnregisterCounter(group)
	}
	return forgotten
}

func (c *Core) outboundCounters(tag string) (t Traffic) {
	if v := c.inst.Stats.GetCounter("outbound>>>" + tag + ">>>traffic>>>uplink"); v != nil {
		t.Up = uint64(max(v.Value(), 0))
	}
	if v := c.inst.Stats.GetCounter("outbound>>>" + tag + ">>>traffic>>>downlink"); v != nil {
		t.Down = uint64(max(v.Value(), 0))
	}
	return t
}

// profileFlows names the counter of the connections that a profile's outbounds have open,
// or is empty for a tag that has none.
func profileFlows(tag string) string {
	group := strings.SplitN(tag, "/", 5)
	if len(group) != 5 {
		return ""
	}
	return "masir-active-flows>>>" + strings.Join(group[:4], "/")
}

func isProfileOutbound(tag string) bool {
	return strings.HasPrefix(tag, "masir-profile/") || strings.HasPrefix(tag, "sub-")
}
