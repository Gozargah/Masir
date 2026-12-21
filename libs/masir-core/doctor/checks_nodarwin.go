//go:build !darwin

package doctor

import "net"

// tailscaleSelfPeered is a macOS-specific Tailscale interface signature; other
// platforms identify Tailscale by interface name or its IPv6 ULA range.
func tailscaleSelfPeered(net.Interface, []net.IP) bool { return false }
