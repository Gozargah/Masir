package main

import (
	"errors"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestResolveNode(t *testing.T) {
	all := []subNodes{
		{sub: &pb.Subscription{Id: "s1", Name: "Work"}, configs: []*pb.SubscriptionConfig{{Id: "aaa", Name: "Frankfurt 1"}, {Id: "bbb", Name: "Frankfurt 2"}, {Id: "ccc", Name: "تهران"}}},
		{sub: &pb.Subscription{Id: "s2", Name: "Home", Local: true}, configs: []*pb.SubscriptionConfig{{Id: "ddd", Name: "Paris"}, {Id: "aaa", Name: "Frankfurt 1"}}},
	}
	for _, tc := range []struct{ q, want string }{
		{"bbb", "s1/bbb"},
		{"s2/aaa", "s2/aaa"},
		{"paris", "s2/ddd"},
		{"kfurt 2", "s1/bbb"},
		{"تهران", "s1/ccc"},
	} {
		s, cfg, err := resolveNode(all, tc.q)
		if err != nil || nodeKey(s.sub.Id, cfg.Id) != tc.want {
			t.Errorf("%q: got %v, %v; want %s", tc.q, cfg, err, tc.want)
		}
	}
	if _, _, err := resolveNode(all, "vless://secret@example.com"); err == nil || strings.Contains(message(err), "secret") {
		t.Errorf("a server's link is shown again: %v", err)
	}
	_, _, err := resolveNode(all, "Frankfurt 1")
	var ue *userError
	if !errors.As(err, &ue) || !strings.Contains(ue.details, "s1/aaa") || !strings.Contains(ue.details, "s2/aaa") {
		t.Errorf("a name two servers share must list both: %v", err)
	}
	for _, q := range []string{"nope", " "} {
		if _, _, err := resolveNode(all, q); err == nil {
			t.Errorf("%q found a server", q)
		}
	}
	// Changing one means an own server first, whatever a provider calls its servers.
	for _, resolve := range []func([]subNodes, string) (subNodes, *pb.SubscriptionConfig, error){resolveOwnNode, resolveEditedNode} {
		if s, cfg, err := resolve(all, "Frankfurt 1"); err != nil || nodeKey(s.sub.Id, cfg.Id) != "s2/aaa" {
			t.Errorf("an own server with a provider's name: %v, %v", cfg, err)
		}
	}
	if _, cfg, err := resolveEditedNode(all, "Frankfurt 2"); err != nil || cfg.Id != "bbb" {
		t.Errorf("a provider's server to edit: %v, %v", cfg, err)
	}
	if _, _, err := resolveOwnNode(all, "Frankfurt 2"); err == nil || !strings.Contains(err.Error(), "masir server copy bbb") {
		t.Errorf("a provider's server: %v", err)
	}
	if err := mustBeOwn(all[0], all[0].configs[0]); err == nil || !strings.Contains(err.Error(), "masir server copy aaa") {
		t.Errorf("changing a provider's server: %v", err)
	}
	if err := mustBeOwn(all[1], all[1].configs[0]); err != nil {
		t.Errorf("changing an own server: %v", err)
	}
}

func TestWhatSubAddAccepts(t *testing.T) {
	for in, want := range map[string]struct{ ok, link bool }{
		"https://example.com/sub": {true, false},
		"HTTP://example.com":      {true, false},
		"vless://id@host:443#x":   {true, true},
		"example.com":             {false, false},
		"":                        {false, false},
	} {
		if got := validateSource(in) == nil; got != want.ok {
			t.Errorf("validateSource(%q) ok = %v", in, got)
		}
		if got := isServerLink(in); got != want.link {
			t.Errorf("isServerLink(%q) = %v", in, got)
		}
	}
}

func TestParseInterval(t *testing.T) {
	for in, want := range map[string]uint32{"60": 60, " 720 ": 720, "default": 0, "Default": 0} {
		if n, err := parseInterval(in); err != nil || *n != want {
			t.Errorf("parseInterval(%q) = %v, %v", in, n, err)
		}
	}
	for _, in := range []string{"", "1", "soon", "99999"} {
		if _, err := parseInterval(in); err == nil {
			t.Errorf("parseInterval(%q) was accepted", in)
		}
	}
}

func TestSettingValuesCompleteAndApply(t *testing.T) {
	for _, s := range settingsTable {
		out, _ := completeSetting(nil, []string{s.key}, "")
		if len(out) != len(s.values()) {
			t.Errorf("%s completes %d of %d values", s.key, len(out), len(s.values()))
		}
		for _, v := range s.values() {
			if _, err := normValue(s, v.Value); err != nil {
				t.Errorf("%s offers %q and refuses it: %v", s.key, v.Value, err)
			}
		}
	}
}
