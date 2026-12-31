//go:build !linux && !freebsd

package leftover

import "context"

const dnsTrace = "the system's DNS changed"

// Look finds nothing: this is about Linux and FreeBSD.
func Look(context.Context) Found { return Found{} }
