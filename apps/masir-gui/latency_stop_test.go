package main

import (
	"testing"
	"time"
)

// A test can be stopped where it was started; its rows stop at once and nothing is reported.
func TestStoppingALatencyTest(t *testing.T) {
	for name, tc := range map[string]struct{ start, stop string }{
		"all":   {"Test Latency (All nodes)", "Stop testing latency"},
		"group": {"Test all marzban configs", "Stop testing marzban"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFastestRig(t, ukServers())
			tt := tester(r.a)
			click(t, tt, tc.start)
			s := r.stream("s1")
			if len(r.a.testing) != 2 {
				t.Fatalf("testing %v", r.a.testing)
			}
			tt.Frame()
			click(t, tt, tc.stop)
			if len(r.a.testing) != 0 || r.a.canStopTests() {
				t.Fatalf("after Stop: testing %v, runs %d", r.a.testing, len(r.a.testRuns))
			}
			select {
			case <-s.ctx.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the stream goes on")
			}
			r.idle()
			tt.Frame()
			if tt.HasText(tc.stop) || r.a.latencyTests != 0 || len(r.a.notices) != 0 {
				t.Errorf("runs %d, notices %q", r.a.latencyTests, r.a.notices)
			}
			click(t, tt, tc.start) // it can be started again
			r.stream("s1")
			r.a.stopTests()
			r.idle()
		})
	}
}
