//go:build darwin || windows

package xray

// Xray adds the routes itself on these systems.
func tunRoutes() *routeHook { return nil }
