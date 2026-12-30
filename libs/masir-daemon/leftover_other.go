//go:build !linux && !freebsd

package daemon

import "context"

// RemoveLeftover has nothing to remove: package leftover finds something only on Linux and FreeBSD.
func RemoveLeftover(context.Context) error { return nil }
