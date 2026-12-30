//go:build !linux

package main

// ancestorEnv needs another process's environment, which only Linux shows as a file.
func ancestorEnv(string) string { return "" }

// progressOf needs the kernel to show another process's connection, which only Linux does
// for an ordinary user.
func progressOf(sshSession) (tcpProgress, bool) { return tcpProgress{}, false }
