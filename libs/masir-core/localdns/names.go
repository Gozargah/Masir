package localdns

import (
	"context"
	"net"
	"time"
)

// lookupTime is how long masir's DNS works on one question: on a slow line it asks again
// after 1.5 and 5 seconds, so that one lost packet isn't a name that doesn't resolve
// (patches/xray-dns-retry.patch).
const lookupTime = 8 * time.Second

// NamesResolve reports whether this system can look up a host name. While the tunnel runs
// its lookups go through it, unlike those of a latency probe, so a probe says nothing about
// them. A failure takes up to lookupTime to tell, so ask beside the probes and not after them.
func NamesResolve(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	_, err := net.DefaultResolver.LookupHost(ctx, "www.gstatic.com")
	return err == nil
}
