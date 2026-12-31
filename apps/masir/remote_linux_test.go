package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestSSHAbove(t *testing.T) {
	const from = "192.0.2.7 51000 198.51.100.1 22"
	type proc struct {
		name, env string // env "-" can't be read
	}
	old := procDir
	t.Cleanup(func() { procDir = old })
	for name, tc := range map[string]struct {
		chain      []proc // from the parent up to init's child
		ssh        bool
		connection string
	}{
		"local":                     {[]proc{{"bash", "HOME=/root"}, {"gnome-terminal", ""}}, false, ""},
		"su from an SSH login":      {[]proc{{"bash", "HOME=/root"}, {"su", "TERM=x"}, {"bash", "A=1\x00SSH_CONNECTION=" + from + "\x00B=2"}, {"sshd-session", ""}}, true, from},
		"sudo from an SSH login":    {[]proc{{"sudo", "TERM=x"}, {"bash", "SSH_CLIENT=192.0.2.7 51000 22\x00SSH_CONNECTION=" + from}, {"sshd", ""}}, true, from},
		"only a terminal's name":    {[]proc{{"su", ""}, {"tmux: server", "SSH_TTY=/dev/pts/0"}}, true, ""},
		"variables without a value": {[]proc{{"bash", "SSH_CONNECTION=\x00SSH_TTY="}}, false, ""},
		"another account's":         {[]proc{{"sh", "HOME=/x"}, {"su", "-"}, {"bash", "-"}, {"sshd", "-"}}, true, ""},
		"dropbear":                  {[]proc{{"ash", "-"}, {"dropbear", "-"}}, true, ""},
		"a name with spaces":        {[]proc{{"tmux: server) S 1 (", ""}, {"sshd", ""}}, true, ""},
		"nothing above is shown":    {nil, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			procDir = t.TempDir()
			pid := os.Getppid()
			for i, p := range tc.chain {
				parent := 1
				if i < len(tc.chain)-1 {
					parent = 1_000_000 + i
				}
				dir := filepath.Join(procDir, strconv.Itoa(pid))
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "stat"), fmt.Appendf(nil, "%d (%s) S %d 7 7 0", pid, p.name, parent), 0o600); err != nil {
					t.Fatal(err)
				}
				if p.env != "-" {
					if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(p.env), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				pid = parent
			}
			if ssh, connection := sshAbove(); ssh != tc.ssh || connection != tc.connection {
				t.Errorf("sshAbove = %v, %q, want %v, %q", ssh, connection, tc.ssh, tc.connection)
			}
		})
	}
}

// The kernel's own files, which a test's can't stand in for.
func TestProcessAt(t *testing.T) {
	p, ok := processAt(os.Getpid())
	if !ok || p.name == "" || p.parent != os.Getppid() {
		t.Errorf("processAt = %+v, %v, want parent %d", p, ok, os.Getppid())
	}
}
