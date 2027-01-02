//go:build darwin || linux || windows

package xray

import (
	"sync/atomic"
	"testing"
	"time"
)

// An update restarts the daemon while another process holds traffic. The tunnel is silent
// then, as on a network that wants a sign-in, and still nothing may leave.
func TestNothingIsAskedOutsideWhileAnUpdateHoldsTraffic(t *testing.T) {
	c := New("")
	holding := false
	may := c.networkMayAnswer(func() bool { return holding })
	began := time.Now()
	if may(began) {
		t.Error("the network may answer without a running Xray")
	}
	heard := new(atomic.Int64)
	c.tunnelDNS.Store(&liveDNS{heard: heard})
	if !may(began) {
		t.Error("the network may not answer though the tunnel is silent")
	}
	holding = true
	if may(began) {
		t.Error("the network may answer while an update holds traffic")
	}
	holding = false
	if !may(began) {
		t.Error("the network may not answer after the update")
	}
	heard.Store(began.Add(time.Second).UnixNano())
	if may(began) {
		t.Error("the network may answer though the tunnel does")
	}
}
