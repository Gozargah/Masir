package service

import "context"

// Ended reports whether the installed service is stopped for good: it won't start its daemon
// again by itself. Its daemon(8) does that after a crash, and lives on in between.
func Ended(ctx context.Context) bool { return !RCRunning(ctx) }
