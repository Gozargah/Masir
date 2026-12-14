package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCLIProviderAndConnectionMessages(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Get https://provider.example/token?secret=private: no such host", "reach the provider"},
		{"provider returned 403 Forbidden", "denied access"},
		{"dial tcp: lookup private: timeout", "timed out"},
		{"parser failure: private", "subscription link"},
	} {
		msg := subscriptionFailure(status.Error(codes.Unavailable, tc.raw))
		if !strings.Contains(msg, tc.want) || strings.Contains(msg, "private") || strings.Contains(msg, "rpc error") {
			t.Fatalf("got %q", msg)
		}
	}
	msg, adv := describe(status.Error(codes.Internal, "proxy: listen tcp 0.0.0.0:7890: bind: address already in use"))
	if strings.Contains(msg, "listen tcp") || !strings.Contains(adv.text, "7890") {
		t.Fatalf("%s %v", msg, adv)
	}
	if msg := shortErr(errors.New("failed: private")); strings.Contains(msg, "private") {
		t.Fatal(msg)
	}
}

func TestFollowClientDiagnosticsOnce(t *testing.T) {
	l := clientLog{path: filepath.Join(t.TempDir(), "masir-gui.log")}
	for i := 0; i < 3; i++ {
		e := diagnostics.Entry{Time: time.Now().Add(time.Duration(i) * time.Second), Component: "desktop", Level: "error", Action: "Check updates", Detail: "https://private.example/token no such host"}
		if err := diagnostics.Append(l.path, e); err != nil {
			t.Fatal(err)
		}
		rows, err := l.read()
		if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Message, "no such host") || strings.Contains(rows[0].Message, "private") {
			t.Fatal(rows, err)
		}
		if rows, err = l.read(); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
}

func TestCombinedLogOrderingAndLimits(t *testing.T) {
	rows := []*pb.LogEntry{{TimestampMs: 3, Level: "error"}, {TimestampMs: 4, Level: "info"}, {TimestampMs: 1, Level: "warn"}, {TimestampMs: 2, Level: "error"}}
	got := recentLogs(filterLogs(rows, "warning"), 2)
	if len(got) != 2 || got[0].TimestampMs != 2 || got[1].TimestampMs != 3 {
		t.Fatal(got)
	}
}
