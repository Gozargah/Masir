//go:build !windows

package paths

import (
	"os"
	"os/user"
	"strconv"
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
	uidOf = func(name string) (string, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return "", err
		}
		return u.Uid, nil
	}
)

// Elevation is what the tool that made this process root says about itself.
type Elevation struct {
	Tool string // "sudo" or "doas"; empty when neither left a trace
	UID  string // the account it was run from; empty when that can't be told
}

// Regular reports whether the command is a regular account's, rather than root's own.
func (e Elevation) Regular() bool { return e.Tool != "" && e.UID != "0" }

// ElevatedFrom reads what sudo and doas leave in the environment: a uid and a name. It means
// something only to a process that is root.
//
// Each tool sets its own variable, whatever the caller put there, but can be told to let the
// other one through (`sudo -E`, doas's keepenv), and then an ordinary process chose it. So a
// variable that says root never hides one that names a regular account, and two that name
// different accounts name nobody.
func ElevatedFrom() Elevation {
	sudo := Elevation{UID: os.Getenv("SUDO_UID")}
	if sudo.UID != "" {
		sudo.Tool = "sudo"
	}
	doas := Elevation{}
	if name := os.Getenv("DOAS_USER"); name != "" {
		doas = Elevation{"doas", doasUID(name)}
	}
	switch {
	case !sudo.Regular() && (doas.Regular() || sudo.Tool == ""):
		return doas
	case doas.Regular() && doas.UID != sudo.UID:
		return Elevation{Tool: sudo.Tool}
	}
	return sudo
}

// doasUID is the uid of the account that doas names, or "". The name comes first: an account
// can be called 1000 and have another uid. A number that is nobody's name is a uid.
func doasUID(name string) string {
	if uid, err := uidOf(name); err == nil {
		return uid
	}
	if n, err := strconv.ParseUint(name, 10, 32); err == nil {
		return strconv.FormatUint(n, 10)
	}
	return ""
}

// RootIsPerson reports whether root is the person using masir, as on a server whose only
// account is root, rather than a regular user's command run through sudo or doas. A `su -`
// or `sudo su -` shell keeps no trace of who opened it, so it counts as root too.
func RootIsPerson() bool { return geteuid() == 0 && !ElevatedFrom().Regular() }
