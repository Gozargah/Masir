//go:build !windows

package identity

import (
	"errors"
	"fmt"
	"os"
	"os/user"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// The process's identity, replaceable in tests.
var (
	geteuid      = os.Geteuid
	elevatedFrom = paths.ElevatedFrom
)

// Resolve returns the current user, or when running as root the user named by flagUser
// (a name or uid), falling back to the account that sudo or doas names. That user may be root
// itself, on a machine whose operator is root, but only by name: a caller that forgot to say
// whom the daemon serves gets an error, not a daemon that quietly serves root.
func Resolve(flagUser string) (Identity, error) {
	if geteuid() != 0 {
		u, err := user.Current()
		if err != nil {
			return Identity{}, err
		}
		return from(u, false), nil
	}
	spec := flagUser
	if spec == "" {
		spec = elevatedFrom().UID
	}
	if spec == "" {
		return Identity{}, errors.New("running as root: pass --user <name|uid> for the user the daemon serves")
	}
	u, err := lookup(spec)
	if err != nil {
		return Identity{}, err
	}
	return from(u, true), nil
}

// Process describes how this process was started, for the daemon's log. A root daemon's
// served user can come from sudo or doas, which is invisible afterwards: that is what made
// a daemon started by a root CLI bind a socket the CLI never looked at.
func Process() string {
	from := elevatedFrom()
	return fmt.Sprintf("euid=%d elevated_by=%q uid=%q", geteuid(), from.Tool, from.UID)
}
