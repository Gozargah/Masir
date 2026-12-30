//go:build !windows

package paths

import (
	"os"
	"os/user"
)

// The process's identity, replaceable in tests.
var (
	geteuid  = os.Geteuid
	rootHome = func() (string, error) {
		u, err := user.LookupId("0")
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	}
)

// SudoUser is the uid of the regular account that sudo was run from, or "" when there is
// no such trace: no sudo, or sudo used by root itself.
func SudoUser() string {
	if uid := os.Getenv("SUDO_UID"); uid != "0" {
		return uid
	}
	return ""
}

// RootIsPerson reports whether root is the person using masir, as on a server whose only
// account is root, rather than a regular user's command run through sudo. A `su -` or
// `sudo su -` shell keeps no trace of who opened it, so it counts as root too.
func RootIsPerson() bool { return geteuid() == 0 && SudoUser() == "" }
