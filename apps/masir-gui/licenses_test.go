package main

import (
	"strings"
	"testing"
)

// A development run has no notices beside the command, so the link opens the web page.
func TestLicensesOpenWithoutABundle(t *testing.T) {
	a := newTestApp(ukServers())
	old := openURL
	t.Cleanup(func() { openURL = old })
	var opened string
	openURL = func(raw string) error { opened = raw; return nil }
	a.openLicenses()
	if !strings.HasSuffix(opened, "/apps/masir/THIRD_PARTY_NOTICES.txt") {
		t.Fatalf("opened %q", opened)
	}
}
