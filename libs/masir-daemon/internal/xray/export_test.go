package xray

import (
	"context"
	"net"
)

// DialTag opens a connection through the outbound that has the tag now.
func (c *Core) DialTag(ctx context.Context, tag, network, addr string) (net.Conn, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dialTagLocked(ctx, tag, network, addr)
}
