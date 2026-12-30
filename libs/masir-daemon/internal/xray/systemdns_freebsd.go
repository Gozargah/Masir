package xray

import (
	"context"
	"fmt"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// EnableSystemDNS is called only by the privileged daemon, after it owns its socket.
// Xray's TUN changes the system's DNS itself here; see systemdns.Recover for the rest.
func (c *Core) EnableSystemDNS() error {
	if err := systemdns.Recover(context.Background()); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.systemDNS = escapeTable{}
	return nil
}

// escapeTable has the kernel's second routing table ready before a TUN needs it.
type escapeTable struct{}

func (escapeTable) before(p *Profile) error {
	raw, _, _, _, err := tunDNS(p)
	if err != nil || raw == "" {
		return err
	}
	if err := systemdns.EnsureEscapeFIB(context.Background()); err != nil {
		return fmt.Errorf("set up the tunnel: %w", err)
	}
	return nil
}

func (escapeTable) after(context.Context, *Profile) error { return nil }

func (escapeTable) close() error { return nil }
