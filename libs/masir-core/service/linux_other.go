//go:build !linux && !windows

package service

func linuxDefinitionPath() string { return "" }
func linuxStatus() Info           { return Info{} }
