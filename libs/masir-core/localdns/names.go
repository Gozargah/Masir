package localdns

import (
	"context"
	"net"
	"time"
)

// NamesResolve reports whether this system can look up a host name. While the tunnel runs
// its lookups go through it, unlike those of a latency probe, so a probe says nothing about
// them.
func NamesResolve(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := net.DefaultResolver.LookupHost(ctx, "www.gstatic.com")
	return err == nil
}
