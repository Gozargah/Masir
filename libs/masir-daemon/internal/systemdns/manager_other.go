//go:build !darwin && !freebsd && !linux && !windows

package systemdns

import "context"

type Manager struct{}

func New() (*Manager, error) { return &Manager{}, nil }

func (m *Manager) Recover() error { return nil }

func (m *Manager) Start(context.Context, string, []string) error { return nil }

func (m *Manager) Stop() error { return nil }

func CheckTunRoute(context.Context, string, string) error { return nil }
