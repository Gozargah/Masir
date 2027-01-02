package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// completions is what the shell is offered for argv, without the descriptions.
func completions(t *testing.T, argv ...string) []string {
	t.Helper()
	f := &jsonCommandDaemon{subs: []*pb.Subscription{
		{Id: "s1", Name: "Work", Configs: []*pb.SubscriptionConfig{{Id: "aaa", Name: "Frankfurt"}}},
		{Id: "s2", Name: "Mine", Local: true, Configs: []*pb.SubscriptionConfig{{Id: "bbb", Name: "Home"}, {Id: "ccc", Name: "Paris"}}},
	}}
	daemonDial = func() (pb.DaemonServiceClient, error) { return f, nil }
	out, _, code := runJSONCommand(t, f, append([]string{"__complete"}, argv...)...)
	if code != 0 {
		t.Fatalf("%v: exit %d", argv, code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if last := lines[len(lines)-1]; last != ":4" { // cobra.ShellCompDirectiveNoFileComp
		t.Errorf("%v: directive %s, want no file names", argv, last)
	}
	var offered []string
	for _, l := range lines[:len(lines)-1] {
		value, _, _ := strings.Cut(l, "\t")
		offered = append(offered, value)
	}
	return offered
}

func TestCompletions(t *testing.T) {
	oldAlive, oldDial, oldEnsure := daemonAliveFn, daemonDial, daemonEnsure
	t.Cleanup(func() { daemonAliveFn, daemonDial, daemonEnsure = oldAlive, oldDial, oldEnsure })
	daemonEnsure = func(bool) error { t.Error("started a daemon"); return errors.New("not in a test") }
	for _, tc := range []struct {
		argv   []string
		want   []string
		daemon bool // the answer comes from it
	}{
		{[]string{"logs", "--level", ""}, []string{"debug", "info", "warn", "error"}, false},
		{[]string{"rules", "add", "--network", ""}, []string{"tcp", "udp", "tcp,udp"}, false},
		{[]string{"rules", "edit", "netflix", "--network", ""}, []string{"tcp", "udp", "tcp,udp"}, false},
		{[]string{"rules", "edit", "netflix", "--unset", ""}, orderedFlags, false},
		{[]string{"rules", "add", "--via", ""}, []string{"aaa", "bbb", "ccc"}, true},
		{[]string{"rules", "edit", "netflix", "--via", ""}, []string{"aaa", "bbb", "ccc"}, true},
		{[]string{"sub", "update", "--name", ""}, []string{"Work", "Mine"}, true},
		{[]string{"server", "share", ""}, []string{"aaa", "bbb", "ccc"}, true},
		{[]string{"server", "copy", ""}, []string{"aaa", "bbb", "ccc"}, true},
		{[]string{"server", "edit", ""}, []string{"aaa", "bbb", "ccc"}, true},
		{[]string{"server", "edit", "bbb", ""}, nil, true},
		{[]string{"server", "rename", ""}, []string{"bbb", "ccc"}, true},
		{[]string{"server", "rename", "bbb", ""}, nil, true},
		{[]string{"server", "remove", ""}, []string{"bbb", "ccc"}, true},
		{[]string{"server", "remove", "bbb", ""}, []string{"ccc"}, true},
		{[]string{"server", "remove", "Home", ""}, []string{"ccc"}, true},
		{[]string{"server", "remove", "s2/bbb", "ccc", ""}, nil, true},
	} {
		daemonAliveFn = func() bool { return true }
		if got := completions(t, tc.argv...); !slices.Equal(got, tc.want) {
			t.Errorf("%v offers %v, want %v", tc.argv, got, tc.want)
		}
		if !tc.daemon {
			continue
		}
		daemonAliveFn = func() bool { return false }
		if got := completions(t, tc.argv...); got != nil {
			t.Errorf("%v without a daemon offers %v", tc.argv, got)
		}
	}
}
