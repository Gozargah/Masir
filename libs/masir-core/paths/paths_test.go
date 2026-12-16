package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConfigDirMatchesConfigDirOfForServedUser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	switch runtime.GOOS {
	case "windows":
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	case "darwin":
	default:
		// Linux ignores XDG_CONFIG_HOME so CLI and root daemon agree.
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config-custom"))
	}
	noCreate, err := ConfigDirNoCreate()
	if err != nil {
		t.Fatal(err)
	}
	if want := ConfigDirOf(home); noCreate != want {
		t.Fatalf("ConfigDirNoCreate = %q, ConfigDirOf = %q", noCreate, want)
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		if want := filepath.Join(home, ".config", "masir"); noCreate != want {
			t.Fatalf("ConfigDirNoCreate = %q, want %q", noCreate, want)
		}
	}
	created, err := ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if created != noCreate {
		t.Fatalf("ConfigDir = %q, ConfigDirNoCreate = %q", created, noCreate)
	}
	if fi, err := os.Stat(created); err != nil || !fi.IsDir() {
		t.Fatalf("created config dir: %v, %v", fi, err)
	}
}

func TestConfigDirNoCreateDoesNotCreate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	} else if runtime.GOOS != "darwin" {
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config-custom"))
	}
	dir, err := ConfigDirNoCreate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("ConfigDirNoCreate left %s behind: %v", dir, err)
	}
}

func TestPrivilegedLogDirIsProtectedPath(t *testing.T) {
	if PrivilegedRunDir == "" {
		t.Fatal("PrivilegedRunDir must not be empty")
	}
	if dir := PrivilegedLogDir(1000); dir == "" || filepath.Dir(dir) != PrivilegedRunDir {
		t.Fatalf("PrivilegedLogDir(1000) = %q, want inside %q", dir, PrivilegedRunDir)
	}
}
