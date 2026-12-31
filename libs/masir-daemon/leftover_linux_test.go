package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

type fakeCleanup struct {
	reserve error
	log     []string
}

func (f *fakeCleanup) Reserve() error { f.log = append(f.log, "lock"); return f.reserve }
func (f *fakeCleanup) Recover() error { f.log = append(f.log, "dns"); return nil }
func (f *fakeCleanup) Stop() error    { f.log = append(f.log, "unlock"); return nil }

type fakeRoutes struct{ *fakeCleanup }

func (f fakeRoutes) Recover() error { f.log = append(f.log, "routes"); return nil }

func TestLeftoversAreRemovedOnlyWithTheLockAndWithoutADaemon(t *testing.T) {
	for _, c := range []struct {
		name           string
		reserve, inUse error
		steps          string
	}{
		{"nobody uses them", nil, nil, "lock routes dns unlock"},
		{"a tunnel runs", systemdns.ErrInUse, nil, "lock"},
		{"the service restarts", nil, errors.New("about to start"), "lock unlock"},
	} {
		f := &fakeCleanup{reserve: c.reserve}
		err := removeLeftover(context.Background(), f, fakeRoutes{f}, func(context.Context) error { return c.inUse })
		if got := strings.Join(f.log, " "); got != c.steps {
			t.Errorf("%s: %q, want %q", c.name, got, c.steps)
		}
		if refused := c.reserve != nil || c.inUse != nil; refused != (err != nil) || refused && !strings.Contains(err.Error(), "nothing was removed") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
