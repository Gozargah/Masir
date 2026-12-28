package main

import (
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Closing the banner quiets this failure while the daemon retries it. Once the connection
// was fine again, the same error is a new failure.
func TestADismissedErrorReturnsWhenItHappensAgain(t *testing.T) {
	const reason = "listen tcp 127.0.0.1:7890: bind: address already in use"
	status := func(a *app, power, running bool, err string) {
		st := proto.Clone(a.status).(*pb.Status)
		st.Settings.Power, st.XrayRunning, st.LastError = power, running, err
		a.applyStatus(st)
	}
	for _, tc := range []struct {
		name           string
		power, running bool
		returns        bool
	}{
		{"between two tries", true, false, false},
		{"it ran in between", true, true, true},
		{"it was off in between", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(ukServers())
			tt := tester(a)
			status(a, true, false, reason)
			tt.Frame()
			if err := tt.Click("Dismiss"); err != nil {
				t.Fatal(err)
			}
			if _, ok := tt.Find("Dismiss"); ok {
				t.Fatal("the banner is still there")
			}
			status(a, tc.power, tc.running, "")
			status(a, true, false, reason)
			tt.Frame()
			if _, ok := tt.Find("Dismiss"); ok != tc.returns {
				t.Fatalf("banner shown: %v", ok)
			}
		})
	}
}
