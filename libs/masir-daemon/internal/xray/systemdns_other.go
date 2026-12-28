//go:build !darwin && !linux && !windows

package xray

// Other platforms keep Xray's own system-DNS handling.
func (c *Core) EnableSystemDNS(bool, func() bool) error { return nil }

func (c *Core) RecoverSystemDNS() error { return nil }
