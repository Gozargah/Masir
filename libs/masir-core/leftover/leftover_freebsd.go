package leftover

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

const dnsTrace = "the system's DNS pointing at its tunnel, which is gone"

// These are replaced in tests.
var (
	resolvers = func(ctx context.Context) string {
		out, _ := exec.CommandContext(ctx, "resolvconf", "-i").Output()
		return string(out)
	}
	interfaces = func() map[string]bool { // whether each is up
		found := map[string]bool{}
		all, _ := net.Interfaces()
		for _, i := range all {
			found[i.Name] = i.Flags&net.FlagUp != 0
		}
		return found
	}
	// serviceRuns also says yes for a service whose daemon(8) is about to start it again.
	serviceRuns = func(ctx context.Context) bool { return service.Installed() && !service.Ended(ctx) }
)

var (
	tunnelName = regexp.MustCompile(`^masir[0-9]+$`)
	// An update leaves its entry under this name for the next daemon.
	handoverEntry = "masir-update"
)

// Look finds what a killed daemon left. The kernel takes the tunnel's interface and its routes
// away with the process, but resolvconf(8) remembers the resolver it was given. What stays in
// the second routing table breaks nothing now, and the next tunnel clears it before it starts:
// the tunnel's own sockets alone use that table.
func Look(ctx context.Context) Found {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	left := false
	for _, name := range strings.Fields(resolvers(ctx)) {
		left = left || name == handoverEntry || tunnelName.MatchString(name)
	}
	if !left || InUse(ctx) != nil {
		return Found{}
	}
	return Found{DNS: true}
}

// InUse returns why what is there isn't left over, or nil: a daemon has its tunnel up, an
// update holds traffic in one of its own, or the service is about to start again.
func InUse(ctx context.Context) error {
	for name, up := range interfaces() {
		if up && tunnelName.MatchString(name) {
			return errors.New("a running masir has its tunnel up")
		}
	}
	if serviceRuns(ctx) {
		return errors.New("the masir service is running or about to start again")
	}
	return nil
}
