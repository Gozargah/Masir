//go:build !windows

package wintun

// Ensure does nothing: only Windows needs Wintun.
func Ensure(string) error { return nil }

// Load does nothing: only Windows needs the DLL.
func Load(string) error { return nil }
