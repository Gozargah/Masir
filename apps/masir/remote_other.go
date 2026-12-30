//go:build !linux && !windows

package main

func remoteDesktop() bool { return false }
