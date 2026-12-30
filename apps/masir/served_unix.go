//go:build !windows

package main

import (
	"fmt"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// otherDaemonFn is replaceable in tests, which must not look at this machine's daemons.
var otherDaemonFn = otherPrivilegedDaemon

// otherOwner is the uid that masir on this machine is already set up for, when that isn't
// uid: whom the installed service serves or, without a service, whom a root daemon does.
// It is "" when nothing is in uid's way.
func otherOwner(uid string) string {
	if serviceIsInstalled() {
		if owner := definedUser(serviceDefinitionPathFn()); owner != uid {
			return owner
		}
		return ""
	}
	return otherDaemonFn(uid)
}

// otherPrivilegedDaemon is whom a root daemon serves instead of uid, or "". Between two
// regular accounts it finds nothing: each may run a daemon of its own.
func otherPrivilegedDaemon(uid string) string {
	if uid != "0" {
		if client.AliveAt(paths.PrivilegedSocketPath(0)) {
			return "0"
		}
		return ""
	}
	socks, _ := filepath.Glob(filepath.Join(paths.PrivilegedRunDir, "*.sock"))
	for _, sock := range socks {
		owner := strings.TrimSuffix(filepath.Base(sock), ".sock")
		if owner != uid && client.AliveAt(sock) {
			return owner
		}
	}
	return ""
}

// otherUserRefusal refuses a client command on a machine that masir already serves to
// another account: this one would find no daemon, or start a second one beside it. Root is
// the case that must not slip through, as a `sudo su -` shell on a desktop looks like a
// server's root. A daemon that already answers this account is used as it is.
func otherUserRefusal(path string) error {
	me := callingUser()
	owner := otherOwner(me)
	if owner == "" || daemonAliveFn() {
		return nil
	}
	return refuseOtherUser(owner, me, path)
}

// refuseOtherUser names the account masir serves, and how to run path as it.
func refuseOtherUser(owner, me, path string) error {
	headline := servesInstead(owner, me)
	switch {
	case owner == "0":
		return advised(headline, "Run it from a root shell:", rootShell(), asPerson(path))
	case me == "0" && accountName(owner) != "":
		return advised(headline, "Run it as that account:", asAccount(owner, asPerson(path)))
	}
	return advised(headline, "Only that account can use it.")
}

// enableRefusal keeps an install from taking the machine over between root and a regular
// account: the other one would be left with settings that no daemon reads.
func enableRefusal(target string) error {
	owner := otherOwner(target)
	if owner == "" || (owner != "0" && target != "0") {
		return nil
	}
	headline := servesInstead(owner, target)
	switch {
	case serviceIsInstalled():
		return advised(headline, "Remove that service first, then install it again:", "masir daemon disable", "masir daemon enable")
	case owner == "0":
		return advised(headline, "Stop it from a root shell first, then try again:", rootShell(), "masir daemon stop")
	case accountName(owner) != "":
		return advised(headline, "Stop it first, then try again:", asAccount(owner, "masir daemon stop"))
	}
	return advised(headline, "Stop it first, then try again.")
}

func servesInstead(owner, me string) string {
	what := "A masir daemon on this machine already serves"
	if serviceIsInstalled() {
		what = "The masir service on this machine serves"
	}
	return fmt.Sprintf("%s %s, not %s.", what, accountLabel(owner), accountLabel(me))
}

// accountName is uid's login name, or "" when it has none.
var accountName = func(uid string) string {
	u, err := user.LookupId(uid)
	if err != nil {
		return ""
	}
	return u.Username
}

func accountLabel(uid string) string {
	if name := accountName(uid); name != "" {
		return name
	}
	return "uid " + uid
}

// asAccount is how root runs cmd as uid, which needs no password and no sudo.
func asAccount(uid, cmd string) string {
	return fmt.Sprintf("su - %s -c %s", accountName(uid), quoteArg(cmd))
}

// rootShell opens a shell that is root's own. `sudo -i` and `doas -s` don't: they leave the
// account behind, and masir takes its commands for that one's.
func rootShell() string {
	if elevated() && elevatedFrom().Tool == "doas" {
		return "doas su -" // what this account may use, even beside a sudo
	}
	if tool := elevator(); tool != "" {
		return tool + " su -"
	}
	return "su -"
}
