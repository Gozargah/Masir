package xray

import (
	"errors"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

func TestInboundState(t *testing.T) {
	const bound, floating = "pass in proto tcp to any port = ssh flags S/SA keep state (if-bound)\n", "block drop all\npass in proto tcp to any port = ssh flags S/SA keep state\n"
	for name, tc := range map[string]struct {
		rules   string
		bpf     error
		refused bool
		want    string
	}{
		"no pf":                                  {"", nil, false, paths.InboundOK},
		"pf, states cover both ways out":         {floating, nil, true, paths.InboundOK},
		"pf, bound states, nothing is refused":   {bound, nil, false, paths.InboundOK},
		"pf, bound states, the tunnel's refused": {bound, nil, true, paths.InboundPFState},
		"no bpf":                                 {floating, errors.New("no such file"), false, paths.InboundNoUDP},
	} {
		if got := inboundState(tc.rules, func() error { return tc.bpf }, func() bool { return tc.refused }); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
