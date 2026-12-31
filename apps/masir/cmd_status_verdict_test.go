package main

import (
	"strings"
	"testing"
)

// The direct probe looks names up outside the tunnel, so it works while they fail inside.
func TestVerdictReportsFailingNamesWhenTheInternetWorks(t *testing.T) {
	good := probeResult{OK: true}
	out, err := captureCommandOutput(t, func() error {
		(&connectivity{Internet: good, Proxy: good, NamesFail: true}).verdict()
		return nil
	})
	if err != nil || !strings.Contains(out, "host names don't resolve") {
		t.Fatalf("got %q, %v", out, err)
	}
}
