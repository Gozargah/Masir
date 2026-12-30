package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// RemoveLeftover removes what a daemon that was killed left in the system's network, as the
// next daemon would: its entry in resolvconf(8), an interface that nobody has open, and the
// default route in the second routing table. It refuses while a daemon uses that or is about to.
func RemoveLeftover(ctx context.Context) error {
	if err := leftover.InUse(ctx); err != nil {
		return fmt.Errorf("nothing was removed: %w", err)
	}
	m, err := systemdns.New()
	if err != nil {
		return err
	}
	if err := m.Recover(); errors.Is(err, systemdns.ErrInUse) {
		return errors.New("nothing was removed: a running masir has its tunnel up")
	} else if err != nil {
		return err
	}
	return nil
}
