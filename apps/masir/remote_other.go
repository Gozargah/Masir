//go:build !linux && !darwin && !windows

package main

func remoteDesktop() bool { return false }

func processAt(int) (process, bool) { return process{}, false }
