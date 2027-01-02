// Package limits holds the waits every part of masir agrees on, so a number means the same
// in the app, the command line and the daemon.
package limits

import "time"

const (
	// Local bounds a read from the daemon, or a helper command that only reads.
	Local = 10 * time.Second
	// Action bounds one thing a person asked for: a small fetch, a change, a service command
	// once it is authorized.
	Action = 30 * time.Second
	// Stall ends a download or a run of probes that made no progress for this long. Such
	// work has no limit on its whole.
	Stall = 60 * time.Second
	// Grace is how much longer a client waits than the daemon's own limit, so that the
	// daemon's answer, and not the client's timeout, is what a person reads.
	Grace = 5 * time.Second
)
