//go:build !windows

package identity

import (
	"os"
	"os/user"
	"strconv"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

func behind(tool, uid string) func() paths.Elevation {
	return func() paths.Elevation { return paths.Elevation{Tool: tool, UID: uid} }
}

// A root daemon serves the account behind sudo, not root. That fallback is what a root CLI's daemon
// used, while the CLI itself looked for root's socket: the mismatch this test pins.
func TestResolveAsRootServesTheSudoUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: there is no regular user to serve")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	oldEUID, oldFrom := geteuid, elevatedFrom
	t.Cleanup(func() { geteuid, elevatedFrom = oldEUID, oldFrom }) // variables in tests are not parallel

	geteuid = func() int { return 0 }
	elevatedFrom = behind("sudo", me.Uid)

	id, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if !id.Privileged {
		t.Error("a root daemon is not privileged")
	}
	if id.UID != os.Getuid() || id.Name != me.Username {
		t.Fatalf("Resolve = %+v, want the sudo user %s", id, me.Username)
	}
}

// Whom a root daemon serves. Root is served only when somebody named it: a caller that
// forgot the flag must fail instead of quietly serving root.
func TestResolveAsRoot(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	oldEUID, oldFrom := geteuid, elevatedFrom
	t.Cleanup(func() { geteuid, elevatedFrom = oldEUID, oldFrom })
	geteuid = func() int { return 0 }

	for _, tc := range []struct {
		name, flag string
		from       func() paths.Elevation
		want       string
	}{
		{name: "a user's uid", flag: me.Uid, want: me.Uid},
		{name: "a user's name", flag: me.Username, want: me.Uid},
		{name: "the flag before sudo", flag: "0", from: behind("sudo", me.Uid), want: "0"},
		{name: "the account behind sudo", from: behind("sudo", me.Uid), want: me.Uid},
		{name: "the account behind doas", from: behind("doas", me.Uid), want: me.Uid},
		{name: "an account behind doas that isn't here", from: behind("doas", "")},
		{name: "root's uid", flag: "0", want: "0"},
		{name: "root's name", flag: "root", want: "0"},
		{name: "root's own sudo", from: behind("sudo", "0"), want: "0"},
		{name: "nobody named"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			elevatedFrom = behind("", "")
			if tc.from != nil {
				elevatedFrom = tc.from
			}
			id, err := Resolve(tc.flag)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("Resolve = %+v, want an error", id)
				}
				return
			}
			if err != nil || !id.Privileged || strconv.Itoa(id.UID) != tc.want || id.Home == "" {
				t.Fatalf("Resolve = %+v, %v; want a privileged daemon for uid %s", id, err, tc.want)
			}
		})
	}
}

// A daemon that isn't root serves its own user, whatever it is told.
func TestResolveAsAUser(t *testing.T) {
	oldEUID := geteuid
	t.Cleanup(func() { geteuid = oldEUID })
	geteuid = func() int { return 1000 }
	id, err := Resolve("0")
	if err != nil || id.Privileged || id.UID != os.Getuid() {
		t.Fatalf("Resolve = %+v, %v", id, err)
	}
}
