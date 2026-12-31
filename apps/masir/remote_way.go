//go:build !linux && !freebsd

package main

// wayBack names the way that what s sends to its client takes.
func wayBack(s sshSession) (string, bool) { return sourceToward(s.client) }
