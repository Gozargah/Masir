package main

import (
	"testing"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestSkippedText(t *testing.T) {
	sub := &pb.Subscription{SkippedCount: 4, Skipped: []*pb.SkippedServer{
		{Name: "Paris", Protocol: "tuic", Reason: "Masir doesn't support TUIC"},
		{Protocol: "tuic", Reason: "Masir doesn't support TUIC"},
		{Name: "Rome", Reason: "it is broken"},
	}}
	if got, want := ui.StripANSI(skippedText(sub, true)), "4 servers\nParis: Masir doesn't support TUIC\nunnamed tuic server: Masir doesn't support TUIC\nRome: it is broken\nand 1 more"; got != want {
		t.Errorf("all = %q", got)
	}
	if got, want := ui.StripANSI(skippedText(sub, false)), "4 servers · see them with masir sub list --nodes\nMasir doesn't support TUIC\nit is broken"; got != want {
		t.Errorf("summary = %q", got)
	}
}
