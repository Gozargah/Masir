//go:build !linux

package main

// progressOf needs the kernel to show another process's connection, which only Linux does
// for an ordinary user.
func progressOf(sshSession) (tcpProgress, bool) { return tcpProgress{}, false }
