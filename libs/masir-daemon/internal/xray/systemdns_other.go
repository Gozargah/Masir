//go:build !darwin && !freebsd && !linux && !windows

package xray

import "context"

// Other platforms keep Xray's own system-DNS handling.
func (c *Core) EnableSystemDNS(bool, func() bool) error { return nil }

func (c *Core) RecoverSystemDNS() error { return nil }

func (c *Core) CheckHeldRoute(context.Context) error { return nil }
