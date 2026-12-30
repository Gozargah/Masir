//go:build !linux

package daemon

import "context"

// RemoveLeftover has nothing to remove: package leftover finds something only on Linux.
func RemoveLeftover(context.Context) error { return nil }
