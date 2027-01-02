package failure

import (
	"fmt"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// What the daemon says when a wait reached its limit. Hint passes these on as they are, so
// the app and the command line say the same.
var (
	ProviderSilent = fmt.Sprintf("the provider didn't answer in %d seconds", int(limits.Action.Seconds()))
	// NothingAdded is ProviderSilent for a subscription that isn't saved yet.
	NothingAdded = ProviderSilent + ". Nothing was added"
)

const (
	// AddressSilent is for a subscription's new address.
	AddressSilent = "the new address didn't answer. The old one is kept"
	// LinksUnread is for servers in links, a file or a paste.
	LinksUnread = "couldn't read these links"
)

// silentHint finds one of them in msg, which is in lowercase.
func silentHint(msg string) string {
	for _, said := range []string{NothingAdded, ProviderSilent, AddressSilent, LinksUnread} {
		if strings.Contains(msg, strings.ToLower(said)) {
			return said
		}
	}
	return ""
}
