//go:build darwin || linux || windows

package xray

import (
	"context"
	"fmt"
	"log"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
)

// routeHook brings the machine's traffic into the TUN where the daemon does that itself.
// Its methods run at the same moments as the system DNS's.
type routeHook struct {
	manager interface {
		Recover() error
		Start(ctx context.Context, tun string) error
		Stop() error
	}
	active string // the TUN inbound that the routes lead to
}

func (r *routeHook) before(p *Profile) error {
	raw, _, _, _, err := tunDNS(p)
	if err != nil {
		return err
	}
	if r.active != "" && raw != r.active {
		r.stop() // the TUN goes away or is replaced
	}
	return nil
}

func (r *routeHook) after(ctx context.Context, p *Profile) error {
	raw, name, _, _, err := tunDNS(p)
	if err != nil || raw == "" || raw == r.active {
		return err
	}
	if err := r.manager.Start(ctx, name); err != nil {
		return fmt.Errorf("configure tunnel routes: %w", err)
	}
	r.active = raw
	steps.Mark(ctx, "routes")
	return nil
}

// stop doesn't fail: a rule that is left behind leads to an empty table once the TUN is
// gone, and the next start removes it.
func (r *routeHook) stop() {
	if err := r.manager.Stop(); err != nil {
		log.Printf("tunnel routes: %v", err)
	}
	r.active = ""
}

// routedDNS sets up the routes before the DNS and takes them away after it.
type routedDNS struct {
	routes *routeHook
	dns    systemDNS
}

func (h *routedDNS) before(p *Profile) error {
	if err := h.dns.before(p); err != nil {
		return err
	}
	return h.routes.before(p)
}

func (h *routedDNS) after(ctx context.Context, p *Profile) error {
	if err := h.routes.after(ctx, p); err != nil {
		return err
	}
	return h.dns.after(ctx, p)
}

func (h *routedDNS) close() error {
	err := h.dns.close()
	h.routes.stop()
	return err
}

func (h *routedDNS) settle() {
	if s, ok := h.dns.(interface{ settle() }); ok {
		s.settle()
	}
}
