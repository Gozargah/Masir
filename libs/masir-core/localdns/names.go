package localdns

import (
	"context"
	"net"
	"time"
)

// lookupTime is how long masir's DNS works on one question: on a slow line it asks again
// after 1.5 and 5 seconds, so that one lost packet isn't a name that doesn't resolve
// (patches/xray-dns-retry.patch). The system's resolver can lose one on the way there too,
// and waits five seconds before it asks again, so it is asked anew every askAgain.
const (
	lookupTime = 8 * time.Second
	askAgain   = 2 * time.Second
)

// NamesResolve reports whether this system can look up a host name. While the tunnel runs
// its lookups go through it, unlike those of a latency probe, so a probe says nothing about
// them. A failure takes lookupTime to tell, so ask beside the probes and not after them.
func NamesResolve(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	return anyAnswer(ctx, askAgain, func(ctx context.Context) bool {
		_, err := net.DefaultResolver.LookupHost(ctx, "www.gstatic.com.") // the dot: not in the network's own domain
		return err == nil
	})
}

// anyAnswer asks every so often, without waiting for the questions before, until one is
// answered or ctx ends.
func anyAnswer(ctx context.Context, every time.Duration, ask func(context.Context) bool) bool {
	answered := make(chan struct{}, 1)
	again := time.NewTicker(every)
	defer again.Stop()
	for {
		go func() {
			if ask(ctx) {
				select {
				case answered <- struct{}{}:
				default:
				}
			}
		}()
		select {
		case <-answered:
			return true
		case <-ctx.Done():
			return false
		case <-again.C:
		}
	}
}
