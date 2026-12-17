//go:build linux

package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigDirIgnoresXDGConfigHome(t *testing.T) {
	for _, tc := range []struct {
		name string
		xdg  string
	}{
		{name: "unset", xdg: ""},
		{name: "relative", xdg: "relative/config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)

			got, err := ConfigDirNoCreate()
			if err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(home, ".config", "masir")
			if got != want {
				t.Fatalf("ConfigDirNoCreate = %q, want %q", got, want)
			}
			if of := ConfigDirOf(home); of != want {
				t.Fatalf("ConfigDirOf(%s) = %q, want %q", home, of, want)
			}
			created, err := ConfigDir()
			if err != nil {
				t.Fatal(err)
			}
			if created != want {
				t.Fatalf("ConfigDir = %q, want %q", created, want)
			}
		})
	}

	t.Run("custom path owned by user", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(home, ".config-custom")
		if err := os.MkdirAll(xdg, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		want := filepath.Join(home, ".config", "masir")
		got, err := ConfigDirNoCreate()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("ConfigDirNoCreate = %q, want %q", got, want)
		}
		if of := ConfigDirOf(home); of != want {
			t.Fatalf("ConfigDirOf(%s) = %q, want %q", home, of, want)
		}
	})
}
