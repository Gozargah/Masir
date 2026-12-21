package main

import (
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestTunDNSNoteSaysIgnored(t *testing.T) {
	s := setting{key: "tunDns", kind: "list"}
	for _, st := range []*pb.Status{{XrayRunning: true}, {}} {
		note := settingNote(s, st)
		if !strings.Contains(note, "ignored") || strings.Contains(note, "applied") || strings.Contains(note, "takes effect") {
			t.Fatalf("tunDns note = %q, want an ignored message", note)
		}
	}
}
