//go:build !windows

package paths

import (
	"errors"
	"testing"
)

func TestRootIsPerson(t *testing.T) {
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	for _, tc := range []struct {
		euid    int
		sudoUID string
		want    bool
	}{
		{euid: 0, sudoUID: "", want: true},
		{euid: 0, sudoUID: "0", want: true},
		{euid: 0, sudoUID: "1000"},
		{euid: 1000, sudoUID: ""},
		{euid: 1000, sudoUID: "0"},
	} {
		geteuid = func() int { return tc.euid }
		t.Setenv("SUDO_UID", tc.sudoUID)
		if got := RootIsPerson(); got != tc.want {
			t.Errorf("euid %d, SUDO_UID=%q: RootIsPerson = %v", tc.euid, tc.sudoUID, got)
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
