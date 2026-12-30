//go:build !darwin && !freebsd

package doctor

// peerInterfaceFor finds nothing here: Xray's TUN puts the gateway address on the
// interface itself (Linux and Windows), and interfaceFor already checks that.
func peerInterfaceFor(string) (string, error) { return "", nil }
