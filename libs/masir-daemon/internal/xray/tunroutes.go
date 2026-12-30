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

// recover removes what a daemon that crashed left behind. The caller has made sure that no
// other daemon's tunnel uses it.
func (r *routeHook) recover() {
	if r == nil || r.active != "" {
		return
	}
	if err := r.manager.Recover(); err != nil {
		log.Printf("tunnel routes: %v", err) // they lead nowhere without the tunnel
	}
}

// stop doesn't fail: a rule that is left behind leads to an empty table once the TUN is
// gone, and the next start removes it.
func (r *routeHook) stop() {
	if err := r.manager.Stop(); err != nil {
		log.Printf("tunnel routes: %v", err)
	}
	r.active = ""
}

// routedDNS sets up the routes before the DNS and takes them away after it. The DNS's
// firewall table makes the kernel track connections. If it came first, the kernel would meet
// a connection from before the tunnel in the middle, often by a reply, and take that for the
// direction it was opened in; the rules that mark replies have to see that packet.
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
	raw, _, _, _, err := tunDNS(p)
	if err != nil {
		return err
	}
	// Another daemon's tunnel may run, whose routes these would replace.
	if d, ok := h.dns.(interface{ reserve() error }); ok && raw != "" {
		if err := d.reserve(); err != nil {
			return fmt.Errorf("configure system DNS: %w", err)
		}
	}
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

// leave leaves the DNS to the next daemon. The routes don't stay: they lead to this one's
// TUN, and what holds traffic meanwhile has its own.
func (h *routedDNS) leave() {
	if d, ok := h.dns.(interface{ leave() }); ok {
		d.leave()
	}
}

func (h *routedDNS) settle() {
	if s, ok := h.dns.(interface{ settle() }); ok {
		s.settle()
	}
}
