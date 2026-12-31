// Package leftover finds what a daemon that was killed left in the system's network. A
// daemon that ends in any other way removes it, and so does the next one that starts with
// the rights for it. Where none starts, somebody has to be told: lookups fail until then.
//
// It needs no rights, so that status, doctor and disconnect can look. Linux and FreeBSD have
// this; see docs/linux-tun-dns.md and docs/freebsd.md.
package leftover

// Found is what was left.
type Found struct {
	DNS    bool // what sends the system's lookups to Masir's resolver
	Routes bool // Linux's routing rules that lead to the tunnel
}

// Any reports whether there is something to remove.
func (f Found) Any() bool { return f.DNS || f.Routes }

// Problem says what is there and what it does, for a person.
func (f Found) Problem() string {
	if f.DNS {
		return "A masir that was killed left " + dnsTrace + ", so names don't resolve and the internet looks down."
	}
	return "A masir that was killed left its routing rules behind. They lead nowhere, so traffic passes them by, but they don't belong there."
}

// Fix is how a person gets rid of it.
const Fix = "Run `masir disconnect`: it cleans up."

// The daemon leaves these notes in paths.PrivilegedRunDir, which goes away with the firewall
// and the routing rules when the machine restarts. Only root can list the firewall's tables.
const (
	// DNSNote is there as long as the daemon's DNS table may be.
	DNSNote = "dns-rule"
	// ValidMarkNote says that src_valid_mark was off before Masir turned it on.
	ValidMarkNote = "src-valid-mark"
	// ReplyMarkNote holds nft's error while nft is there but can't mark replies to
	// connections from the network. Nothing is left over then: doctor shows it.
	ReplyMarkNote = "reply-marks"
)
