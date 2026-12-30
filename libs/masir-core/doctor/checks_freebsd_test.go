package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
)

func freebsdSeams(t *testing.T, left bool, resolv string, resolves bool) {
	t.Helper()
	oldConf, oldLeft, oldLookup := resolvConf, findLeftover, lookupHost
	t.Cleanup(func() { resolvConf, findLeftover, lookupHost = oldConf, oldLeft, oldLookup })
	findLeftover = func(context.Context) leftover.Found { return leftover.Found{DNS: left} }
	resolvConf = filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte(resolv), 0o600); err != nil {
		t.Fatal(err)
	}
	lookupHost = func(context.Context, string) ([]string, error) {
		if !resolves {
			return nil, errors.New("server misbehaving")
		}
		return []string{"192.0.2.9"}, nil
	}
}

func TestSystemResolver(t *testing.T) {
	up := Env{DaemonRunning: true, TunRunning: true, TunGateway: "10.10.20.1/24"}
	off := Env{DaemonRunning: true, TunGateway: "10.10.20.1/24"}
	for name, tc := range map[string]struct {
		env            Env
		left           bool
		resolv         string
		resolves       bool
		state          State
		summary, fixes string
	}{
		"connected":                      {up, false, "nameserver 10.10.20.1\n", true, OK, "10.10.20.1", ""},
		"connected through a forwarder":  {up, false, "nameserver 127.0.0.1\n", true, OK, "through a local resolver", ""},
		"a forwarder that wants DNSSEC":  {up, false, "nameserver 127.0.0.1\n", false, Fail, "", "local_unbound restart"},
		"off":                            {off, false, "nameserver 192.0.2.1\n", true, OK, "system", ""},
		"killed, the next daemon is up":  {off, true, "nameserver 10.10.20.1\n", false, Fail, "", "masir disconnect"},
		"killed, and no daemon answers":  {Env{}, true, "nameserver 10.10.20.1\n", false, Fail, "", "masir disconnect"},
		"no daemon, but nothing is left": {Env{}, false, "nameserver 192.0.2.1\n", true, OK, "system", ""},
	} {
		t.Run(name, func(t *testing.T) {
			freebsdSeams(t, tc.left, tc.resolv, tc.resolves)
			r := checkSystemResolver(context.Background(), tc.env)
			if r.State != tc.state || r.Summary != tc.summary || !strings.Contains(r.Fix, tc.fixes) {
				t.Errorf("got %+v", r)
			}
		})
	}
}

func TestRouteInterface(t *testing.T) {
	out := "   route to: 1.1.1.1\ndestination: 1.0.0.0\n       mask: 255.0.0.0\n    gateway: 10.10.20.1\n        fib: 0\n  interface: masir0\n      flags: <UP,GATEWAY,DONE,STATIC>\n"
	if got := routeInterface(out); got != "masir0" {
		t.Errorf("interface = %q", got)
	}
}

func TestCheckInbound(t *testing.T) {
	old := inboundFile
	t.Cleanup(func() { inboundFile = old })
	inboundFile = filepath.Join(t.TempDir(), "inbound")
	on := Env{TunRunning: true}
	if r := checkInbound(context.Background(), on); r.State != Skip {
		t.Errorf("nothing said: %+v", r)
	}
	for says, want := range map[string]struct {
		state State
		text  string
	}{
		"ok\n":       {OK, ""},
		"if-bound\n": {Warn, "pass out quick on masir0 no state"},
		"udp\n":      {Warn, "/dev/bpf"},
	} {
		if err := os.WriteFile(inboundFile, []byte(says), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := checkInbound(context.Background(), on); r.State != want.state || !strings.Contains(r.Fix, want.text) {
			t.Errorf("%q: %+v", says, r)
		}
		if r := checkInbound(context.Background(), Env{}); r.State != Skip {
			t.Errorf("tunnel off: %+v", r)
		}
	}
	if names := TunnelRoutes(); len(names) != 2 {
		t.Errorf("connect runs %d checks", len(names))
	}
}
