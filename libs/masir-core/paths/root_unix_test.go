//go:build !windows

package paths

import (
	"errors"
	"testing"
)

// accounts stubs the names that this system knows.
func accounts(t *testing.T, uids map[string]string) {
	t.Helper()
	old := uidOf
	t.Cleanup(func() { uidOf = old })
	uidOf = func(name string) (string, error) {
		if uid, ok := uids[name]; ok {
			return uid, nil
		}
		return "", errors.New("no such account")
	}
}

func TestElevatedFrom(t *testing.T) {
	accounts(t, map[string]string{"root": "0", "toor": "0", "alice": "1000", "bob": "1001", "4242": "1002"})
	for _, tc := range []struct {
		name, sudo, doas string
		want             Elevation
		regular          bool
	}{
		{name: "neither"},
		{name: "sudo", sudo: "1000", want: Elevation{"sudo", "1000"}, regular: true},
		{name: "root's own sudo", sudo: "0", want: Elevation{"sudo", "0"}},
		{name: "doas", doas: "alice", want: Elevation{"doas", "1000"}, regular: true},
		{name: "root's own doas", doas: "root", want: Elevation{"doas", "0"}},
		{name: "another name of root", doas: "toor", want: Elevation{"doas", "0"}},
		{name: "a name made of digits", doas: "4242", want: Elevation{"doas", "1002"}, regular: true},
		{name: "a uid without a name", doas: "5000", want: Elevation{"doas", "5000"}, regular: true},
		{name: "root's uid without a name", doas: "00", want: Elevation{"doas", "0"}},
		{name: "a name that isn't here", doas: "carol", want: Elevation{"doas", ""}, regular: true},
		{name: "a negative number", doas: "-1", want: Elevation{"doas", ""}, regular: true},
		{name: "doas in a root shell of sudo", sudo: "1000", doas: "root", want: Elevation{"sudo", "1000"}, regular: true},
		{name: "sudo in a root shell of doas", sudo: "0", doas: "alice", want: Elevation{"doas", "1000"}, regular: true},
		{name: "both, the same account", sudo: "1000", doas: "alice", want: Elevation{"sudo", "1000"}, regular: true},
		{name: "both, different accounts", sudo: "1001", doas: "alice", want: Elevation{"sudo", ""}, regular: true},
		{name: "both, and one isn't here", sudo: "1000", doas: "carol", want: Elevation{"sudo", ""}, regular: true},
	} {
		t.Setenv("SUDO_UID", tc.sudo)
		t.Setenv("DOAS_USER", tc.doas)
		if got := ElevatedFrom(); got != tc.want || got.Regular() != tc.regular {
			t.Errorf("%s: %+v, regular %v; want %+v, %v", tc.name, got, got.Regular(), tc.want, tc.regular)
		}
	}
}

func TestRootIsPerson(t *testing.T) {
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	accounts(t, map[string]string{"root": "0", "alice": "1000"})
	for _, tc := range []struct {
		euid    int
		sudoUID string
		doas    string
		want    bool
	}{
		{euid: 0, doas: "root", want: true},
		{euid: 0, doas: "alice"},
		{euid: 0, doas: "gone"},
		{euid: 0, sudoUID: "", want: true},
		{euid: 0, sudoUID: "0", want: true},
		{euid: 0, sudoUID: "1000"},
		{euid: 1000, sudoUID: ""},
		{euid: 1000, sudoUID: "0"},
	} {
		geteuid = func() int { return tc.euid }
		t.Setenv("SUDO_UID", tc.sudoUID)
		t.Setenv("DOAS_USER", tc.doas)
		if got := RootIsPerson(); got != tc.want {
			t.Errorf("euid %d, SUDO_UID=%q, DOAS_USER=%q: RootIsPerson = %v", tc.euid, tc.sudoUID, tc.doas, got)
		}
	}
}

// `su` without a login shell leaves $HOME at another account's home. Root's client must
// still find the directory of the daemon that serves root.
func TestRootsConfigDirIgnoresHome(t *testing.T) {
	oldID, oldHome := geteuid, rootHome
	t.Cleanup(func() { geteuid, rootHome = oldID, oldHome })
	geteuid = func() int { return 0 }
	rootHome = func() (string, error) { return "/root", nil }
	t.Setenv("HOME", "/home/someone")
	t.Setenv("DOAS_USER", "")

	t.Setenv("SUDO_UID", "")
	if dir, err := ConfigDirNoCreate(); err != nil || dir != ConfigDirOf("/root") {
		t.Errorf("root's directory = %q, %v", dir, err)
	}
	t.Setenv("SUDO_UID", "1000")
	if dir, err := ConfigDirNoCreate(); err != nil || dir != ConfigDirOf("/home/someone") {
		t.Errorf("behind sudo = %q, %v", dir, err)
	}
	t.Setenv("SUDO_UID", "")
	rootHome = func() (string, error) { return "", errors.New("no passwd entry") }
	if dir, err := ConfigDirNoCreate(); err == nil {
		t.Errorf("without a passwd entry = %q, want an error rather than $HOME", dir)
	}
}
