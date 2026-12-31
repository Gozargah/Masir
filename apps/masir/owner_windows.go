//go:build windows

package main

import "os"

// preserveOwner is Unix-only; Windows keeps the ACL of the directory.
func preserveOwner(_, _ string) {}

// openLogOf isn't needed where nothing runs masir through doas.
func openLogOf(string, string) (*os.File, error) {
	return nil, fail("--detach isn't supported on Windows")
}
