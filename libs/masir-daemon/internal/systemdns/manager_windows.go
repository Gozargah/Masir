//go:build windows

package systemdns

import "context"

// Manager on Windows leaves adapter DNS to Xray's TUN (configured with
// Masir's loopback resolver) and relies on WFP's loopback permit. This type
// exists so the daemon's cross-platform system-DNS lifecycle is uniform.
type Manager struct{}

func New() (*Manager, error) { return &Manager{}, nil }

func (m *Manager) Recover() error { return nil }

func (m *Manager) Start(context.Context, string, []string) error { return nil }

func (m *Manager) Stop() error { return nil }

func (m *Manager) Leave() {}

func (m *Manager) Adopt() {}

// CheckTunRoute is a no-op on Windows: Xray's TUN adapter owns the route.
func CheckTunRoute(context.Context, string, string) error { return nil }
