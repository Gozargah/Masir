package main

import (
	"strings"
	"testing"
)

// The direct probe looks names up outside the tunnel, so it works while they fail inside.
func TestVerdictReportsFailingNamesWhenTheInternetWorks(t *testing.T) {
	good := probeResult{OK: true}
	for _, proxy := range []probeResult{good, {Skipped: "no proxy selected"}} {
		c := &connectivity{Internet: good, Proxy: proxy, NamesFail: true}
		out, err := captureCommandOutput(t, func() error {
			c.verdict()
			return nil
		})
		if err != nil || !strings.Contains(out, "host names don't resolve") || !c.failed() {
			t.Errorf("%+v: got %q, %v, failed %v", proxy, out, err, c.failed())
		}
	}
}
