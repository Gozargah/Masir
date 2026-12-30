// Package tunroute holds the numbers that Masir's Linux routing rules use while the tunnel
// runs. The daemon adds the rules; doctor reads them back. See docs/linux-tun-routing.md.
package tunroute

const (
	// Table holds the tunnel's default routes. The main table keeps the machine's own.
	Table = 7353

	// ReplyMark is the packet mark of replies to connections that came in from the network.
	// It is one bit, so that it can be added to a mark that somebody else set, and it is
	// clear of the bits that Masir's sockets (0x353), Tailscale (0xff0000), WireGuard
	// (0xca6c) and Kubernetes (0xc000) use.
	ReplyMark = 0x2000

	// The rules' priorities, right before the main table's (32766): rules of other VPNs and
	// of the administrator come first, as they did when the tunnel's route was in main.
	PriorityAddress = 32762 // without nft: from <own address>
	PrioritySocket  = 32763 // Masir's own sockets
	PriorityLocal   = 32764 // main without its default routes
	PriorityTunnel  = 32765 // Table
)
