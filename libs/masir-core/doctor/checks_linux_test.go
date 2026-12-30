//go:build linux

package doctor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// linuxSeams restores the Linux-only seams after the test.
func linuxSeams(t *testing.T) {
	t.Helper()
	oldRun, oldSEL, oldLabel, oldBin, oldV6, oldLook, oldDial := runCommand, selinuxEnforcing, binaryLabelOK, serviceBinary, hasIPv6, lookPath, dialIPv6
	t.Cleanup(func() {
		runCommand, selinuxEnforcing, binaryLabelOK, serviceBinary, hasIPv6, lookPath, dialIPv6 = oldRun, oldSEL, oldLabel, oldBin, oldV6, oldLook, oldDial
	})
}

func TestLocalMTURejectionParsing(t *testing.T) {
	cases := map[string]string{
		"ping: local error: Message too long, mtu=1400":                  "mtu 1400",
		"ping: local error: message too long":                            "rejected locally",
		"ping: sendmsg: EMSGSIZE":                                        "rejected locally",
		"1 packets transmitted, 0 received, 100% packet loss, time 0ms":  "",
		"From 10.10.20.1 icmp_seq=1 Frag needed and DF set (mtu = 1420)": "mtu 1420",
	}
	for in, want := range cases {
		if got := localMTURejection(in); got != want {
			t.Errorf("localMTURejection(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckMTUCases(t *testing.T) {
	linuxSeams(t)
	lookPath = func(string) (string, error) { return "/usr/bin/ping", nil }
	env := Env{TunRunning: true}
	dfProbe := func(args []string) bool {
		for _, a := range args {
			if a == "do" {
				return true
			}
		}
		return false
	}

	// Small packets pass, full-size ones are rejected locally: the path MTU is
	// below 1500, which is not a blackhole and must not warn about stalls.
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if dfProbe(args) {
			return []byte("ping: local error: Message too long, mtu=1400"), errors.New("exit status 2")
		}
		return []byte("1 packets transmitted, 1 received, 0% packet loss"), nil
	}
	r := checkMTU(context.Background(), env)
	if r.State != OK || !strings.Contains(r.Detail, "below 1500") {
		t.Fatalf("local rejection = %+v, want OK explaining the smaller MTU", r)
	}

	// Small packets pass, full-size ones vanish with no local error: blackhole.
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if dfProbe(args) {
			return []byte("1 packets transmitted, 0 received, 100% packet loss"), errors.New("exit status 1")
		}
		return []byte("1 packets transmitted, 1 received, 0% packet loss"), nil
	}
	r = checkMTU(context.Background(), env)
	if r.State != Warn || !strings.Contains(r.Detail, "no reply") {
		t.Fatalf("blackhole = %+v, want Warn naming the missing reply", r)
	}

	// busybox's ping has no -M: it proves nothing, and is not a blackhole.
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if dfProbe(args) {
			return []byte("ping: unrecognized option: M\nBusyBox v1.37.0 multi-call binary."), errors.New("exit status 1")
		}
		return []byte("1 packets transmitted, 1 packets received, 0% packet loss"), nil
	}
	if r := checkMTU(context.Background(), env); r.State != Skip {
		t.Fatalf("busybox ping = %+v, want Skip", r)
	}

	// Nothing answers even a small ping: the probe proves nothing, so skip.
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("100% packet loss"), errors.New("exit status 1")
	}
	if r := checkMTU(context.Background(), env); r.State != Skip {
		t.Fatalf("no connectivity = %+v, want Skip", r)
	}

	// No ping binary at all: skip without pretending to have probed.
	lookPath = func(string) (string, error) { return "", errors.New("executable file not found") }
	if r := checkMTU(context.Background(), env); r.State != Skip || !strings.Contains(r.Detail, "not installed") {
		t.Fatalf("no ping = %+v, want Skip naming the missing tool", r)
	}
}

func TestCheckChurn(t *testing.T) {
	linuxSeams(t)
	now := time.Now()
	starts := make([]time.Time, 8)
	for i := range starts {
		starts[i] = now.Add(-time.Duration(i) * time.Minute)
	}
	if r := checkChurn(context.Background(), Env{DaemonRunning: true, XrayStarts: starts}); r.State != Warn || !strings.Contains(r.Detail, "8 times") {
		t.Fatalf("churn = %+v, want Warn with the count", r)
	}
	// Starts outside the window are history, not churn.
	if r := checkChurn(context.Background(), Env{DaemonRunning: true, XrayStarts: []time.Time{now.Add(-time.Hour)}}); r.State != OK {
		t.Fatalf("old starts = %+v, want OK", r)
	}
	if r := checkChurn(context.Background(), Env{}); r.State != Skip {
		t.Fatalf("daemon down = %+v, want Skip", r)
	}
	if r := checkChurn(context.Background(), Env{DaemonRunning: true, LogsError: "unavailable"}); r.State != Skip {
		t.Fatalf("unreadable log = %+v, want Skip", r)
	}
}

func TestCheckDefaultRoute(t *testing.T) {
	linuxSeams(t)
	// 127.0.0.1 lives on lo on every platform, so it stands in for the tunnel
	// gateway that the check looks up.
	env := Env{TunRunning: true, TunGateway: "127.0.0.1/24"}
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("default via 192.168.1.1 dev wlo1 proto dhcp metric 600\ndefault via 127.0.0.1 dev lo proto static metric 10\n"), nil
	}
	if r := checkDefaultRoute(context.Background(), env); r.State != OK || !strings.Contains(r.Detail, "metric 10") {
		t.Fatalf("tunnel wins = %+v, want OK", r)
	}
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("default via 192.168.1.1 dev wlo1 proto dhcp metric 10\ndefault via 127.0.0.1 dev lo proto static metric 600\n"), nil
	}
	if r := checkDefaultRoute(context.Background(), env); r.State != Warn || !strings.Contains(r.Detail, "wlo1") {
		t.Fatalf("other interface wins = %+v, want Warn naming it", r)
	}
}

func TestCheckSELinuxLabel(t *testing.T) {
	linuxSeams(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "masir")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	serviceBinary = func() string { return bin }

	selinuxEnforcing = func() bool { return false }
	if r := checkSELinux(context.Background(), Env{}); r.State != Skip {
		t.Fatalf("no SELinux = %+v, want Skip", r)
	}
	selinuxEnforcing = func() bool { return true }
	binaryLabelOK = func(string) bool { return true }
	if r := checkSELinux(context.Background(), Env{}); r.State != OK {
		t.Fatalf("labelled = %+v, want OK", r)
	}
	binaryLabelOK = func(string) bool { return false }
	r := checkSELinux(context.Background(), Env{})
	if r.State != Fail || !strings.Contains(r.Fix, "restorecon") {
		t.Fatalf("bad label = %+v, want Fail with the restorecon fix", r)
	}
}

func TestCheckAVC(t *testing.T) {
	linuxSeams(t)
	selinuxEnforcing = func() bool { return true }
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("type=AVC avc:  denied  { name_connect } for  pid=1 comm=\"masir\"\n"), nil
	}
	if r := checkAVC(context.Background(), Env{}); r.State != Warn || !strings.Contains(r.Detail, "1 SELinux denials") {
		t.Fatalf("denials = %+v, want Warn with the count", r)
	}
	// A clean window only proves "no denials" when the journal actually carries
	// audit records; the probe asks for the latest one.
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "-n" {
				return []byte("type=USER msg=audit(1.2:3): user pid=1 uid=0\n"), nil
			}
		}
		return []byte(""), nil
	}
	if r := checkAVC(context.Background(), Env{}); r.State != OK {
		t.Fatalf("clean = %+v, want OK", r)
	}
	// journald's hint says the rest of the system journal was unreadable.
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("Hint: You are currently not seeing messages from other users and the system.\n"), nil
	}
	if r := checkAVC(context.Background(), Env{}); r.State != Skip || !strings.Contains(r.Detail, "cannot read") {
		t.Fatalf("unreadable system journal = %+v, want Skip naming the reason", r)
	}
	// An empty audit stream without the audit transport is not a clean result.
	runCommand = func(context.Context, string, ...string) ([]byte, error) { return []byte(""), nil }
	if r := checkAVC(context.Background(), Env{}); r.State != Skip || !strings.Contains(r.Detail, "no audit records") {
		t.Fatalf("absent audit transport = %+v, want Skip", r)
	}
}

func TestCheckIPv6SkipsWithoutConfiguration(t *testing.T) {
	linuxSeams(t)
	hasIPv6 = func() bool { return false }
	r := checkIPv6(context.Background(), Env{TunRunning: true})
	if r.State != Skip || !strings.Contains(r.Detail, "no global IPv6") {
		t.Fatalf("no IPv6 = %+v, want Skip", r)
	}
}

func TestCheckIPv6FastFail(t *testing.T) {
	linuxSeams(t)
	hasIPv6 = func() bool { return true }
	dialIPv6 = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp6", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	r := checkIPv6(context.Background(), Env{TunRunning: true})
	if r.State != OK || r.Summary != "fast-fail" {
		t.Fatalf("refused = %+v, want OK fast-fail", r)
	}
	dialIPv6 = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("i/o timeout")
	}
	r = checkIPv6(context.Background(), Env{TunRunning: true})
	if r.State != Warn || r.Fix == "" {
		t.Fatalf("timeout = %+v, want Warn with a fix", r)
	}
	dialIPv6 = func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		c2.Close()
		return c1, nil
	}
	r = checkIPv6(context.Background(), Env{TunRunning: true})
	if r.State != OK || r.Summary != "through the tunnel" {
		t.Fatalf("connected = %+v, want OK through the tunnel", r)
	}
}

// The app shows these results to someone who may never open a terminal.
func TestLinuxAppWording(t *testing.T) {
	brokenSeams(t)
	linuxSeams(t)
	selinuxEnforcing = func() bool { return true }
	binaryLabelOK = func(string) bool { return false }
	bin := filepath.Join(t.TempDir(), "masir")
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	serviceBinary = func() string { return bin }
	hasIPv6 = func() bool { return true }
	lookPath = func(string) (string, error) { return "ping", nil }
	dialIPv6 = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New(rawError) }
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "journalctl":
			return []byte("avc: denied { read } comm=masir\n"), nil
		case name == "ip":
			return []byte("default via 192.0.2.1 dev eth0 metric 100\n"), nil
		case slices.Contains(args, "1472"): // the full-size ping
			return []byte(rawError), errors.New("exit status 1")
		}
		return nil, nil
	}
	env := wordingEnvs(App)[1]
	env.LastError, env.TunGateway = "", "127.0.0.1/8" // the loopback stands in for the tunnel
	for range 7 {
		env.XrayStarts = append(env.XrayStarts, time.Now())
	}
	for _, c := range platformChecks() {
		r := c.Run(context.Background(), env)
		if r.State != Warn && r.State != Fail {
			t.Errorf("%s = %+v, want the problem this test sets up", c.ID, r)
		}
		checkAppWords(t, c.ID, r)
	}
	for _, env := range wordingEnvs(App) {
		for _, c := range platformChecks() {
			checkAppWords(t, c.ID, c.Run(context.Background(), env))
		}
	}
}
