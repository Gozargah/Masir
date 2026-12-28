package main

import (
	"context"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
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

// The daemon follows these as it saves them, whether masir is on or off. The rest go into
// Xray's config, which waits for the next connect while masir is off.
func TestSettingNoteWhileOff(t *testing.T) {
	const waits = "takes effect when you connect"
	for key, want := range map[string]string{
		"analytics":     "applied",
		"alwaysOnProxy": "applied",
		"subInterval":   "the daemon uses it from now on",
		"updateChannel": "the daemon uses it for update checks",
		"routingMode":   waits,
		"mixedPort":     waits,
		"rulesEnabled":  waits,
		"allowLan":      waits,
		"dohDns":        waits,
		"dnsServers":    waits,
		"logLevel":      waits,
		"gateway":       waits,
	} {
		s, err := findSetting(key)
		if err != nil {
			t.Fatal(err)
		}
		if note := settingNote(s, &pb.Status{}); note != want {
			t.Errorf("%s: note = %q, want %q", key, note, want)
		}
	}
}

func TestSettingsSetTakesOneValueUnlessItIsAList(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string // the refusal, or "" when it is saved
	}{
		{[]string{"dohDns", "https://1.1.1.1/dns-query"}, ""},
		{[]string{"dohDns", "https://1.1.1.1/dns-query", "https://9.9.9.9/dns-query"}, "dohDns takes one value"},
		{[]string{"dohDns", "https://1.1.1.1/dns-query,https://9.9.9.9/dns-query"}, "https:// URL"},
		{[]string{"dohDns", "https://1.1.1.1/dns-query https://9.9.9.9/dns-query"}, "https:// URL"},
		{[]string{"mixedPort", "7891", "7892"}, "mixedPort takes one value"},
		{[]string{"dnsServers", "1.1.1.1", "9.9.9.9"}, ""},
		{[]string{"dnsServers", "1.1.1.1,9.9.9.9"}, ""},
	} {
		f := &settingsDaemon{}
		useSettingsDaemon(t, f)
		_, err := captureCommandOutput(t, func() error { return cmdSettingsSet(args{pos: tc.argv}) })
		if tc.want == "" {
			if err != nil || len(f.updates) != 1 {
				t.Errorf("%v: %v, %d saved, want it saved", tc.argv, err, len(f.updates))
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(f.updates) != 0 {
			t.Errorf("%v: %v, %d saved, want %q and nothing saved", tc.argv, err, len(f.updates), tc.want)
		}
	}
}

// settingsDaemon saves settings and answers with a masir that is off.
type settingsDaemon struct {
	pb.DaemonServiceClient
	updates []*pb.UpdateSettingsRequest
}

func (f *settingsDaemon) UpdateSettings(_ context.Context, req *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	f.updates = append(f.updates, req)
	return &pb.UpdateSettingsResponse{}, nil
}

func (f *settingsDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{}}, nil
}

func useSettingsDaemon(t *testing.T, f *settingsDaemon) {
	t.Helper()
	old := cachedClient
	cachedClient = f
	t.Cleanup(func() { cachedClient = old })
}
