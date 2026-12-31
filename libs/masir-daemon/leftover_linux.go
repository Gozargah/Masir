package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/linuxroutes"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// RemoveLeftover removes what a daemon that was killed left in the system's network, as the
// next daemon would. It refuses while a daemon uses that or is about to, and as long as this
// runs none can begin to: it has the lock that a daemon needs for its tunnel.
func RemoveLeftover(ctx context.Context) error {
	dns, err := systemdns.New()
	if err != nil {
		return err
	}
	return removeLeftover(ctx, dns, linuxroutes.New(), leftover.InUseBesidesLock)
}

func removeLeftover(ctx context.Context, dns interface {
	Reserve() error
	Recover() error
	Stop() error
}, routes interface{ Recover() error }, inUse func(context.Context) error) error {
	if err := dns.Reserve(); errors.Is(err, systemdns.ErrInUse) {
		return errors.New("nothing was removed: a running masir has its tunnel up")
	} else if err != nil {
		return err
	}
	defer dns.Stop() // gives up the lock, if Recover didn't
	if err := inUse(ctx); err != nil {
		return fmt.Errorf("nothing was removed: %w", err)
	}
	// The routes first: Recover gives up the lock.
	return errors.Join(routes.Recover(), dns.Recover())
}
