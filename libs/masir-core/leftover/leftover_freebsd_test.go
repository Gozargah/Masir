package leftover

import (
	"context"
	"testing"
)

func TestOnlyADeadTunnelsResolverIsLeftOver(t *testing.T) {
	oldResolvers, oldInterfaces, oldRuns := resolvers, interfaces, serviceRuns
	t.Cleanup(func() { resolvers, interfaces, serviceRuns = oldResolvers, oldInterfaces, oldRuns })
	for name, c := range map[string]struct {
		entries string
		ifs     map[string]bool
		service bool
		want    bool
	}{
		"a killed daemon":              {"em0 masir0\n", map[string]bool{"em0": true}, false, true},
		"its interface stayed, down":   {"em0 masir0\n", map[string]bool{"em0": true, "masir0": false}, false, true},
		"an update that never went on": {"em0 masir-update\n", map[string]bool{"em0": true}, false, true},
		"a running tunnel":             {"em0 masir0\n", map[string]bool{"em0": true, "masir0": true}, false, false},
		"an update holds traffic":      {"em0 masir-update\n", map[string]bool{"em0": true, "masir1": true}, false, false},
		"the service starts it again":  {"em0 masir0\n", map[string]bool{"em0": true}, true, false},
		"nothing of masir's":           {"em0 wg0 masirade0\n", map[string]bool{"em0": true}, false, false},
		"no resolvconf, or no entries": {"", map[string]bool{"em0": true}, false, false},
	} {
		resolvers = func(context.Context) string { return c.entries }
		interfaces = func() map[string]bool { return c.ifs }
		serviceRuns = func(context.Context) bool { return c.service }
		if got := Look(context.Background()); got != (Found{DNS: c.want}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
