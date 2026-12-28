//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// A Path value that isn't text can't be extended, and must not be replaced either.
func TestAnUnreadableUserPathIsLeftAlone(t *testing.T) {
	old := userEnvKey
	userEnvKey = fmt.Sprintf(`Software\MasirTest-%d`, os.Getpid())
	key := userEnvKey
	t.Cleanup(func() {
		userEnvKey = old
		_ = registry.DeleteKey(registry.CURRENT_USER, key)
	})
	const dir = `C:\Masir\bin`
	if v, err := userPath(); v != "" || err != nil {
		t.Fatalf("no key: %q, %v", v, err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if v, err := userPath(); v != "" || err != nil {
		t.Fatalf("no value: %q, %v", v, err)
	}

	mine := []byte("the person's own")
	if err := k.SetBinaryValue("Path", mine); err != nil {
		t.Fatal(err)
	}
	if addUserPath(dir) == nil || removeUserPath(dir) == nil {
		t.Fatal("changed a PATH that couldn't be read")
	}
	if got, _, err := k.GetBinaryValue("Path"); err != nil || string(got) != string(mine) {
		t.Fatalf("the value is now %q, %v", got, err)
	}

	if err := k.SetStringValue("Path", `C:\Other`); err != nil {
		t.Fatal(err)
	}
	if err := addUserPath(dir); err != nil {
		t.Fatal(err)
	}
	if v, err := userPath(); v != `C:\Other;`+dir || err != nil {
		t.Fatalf("added: %q, %v", v, err)
	}
	if err := removeUserPath(dir); err != nil {
		t.Fatal(err)
	}
	if v, err := userPath(); v != `C:\Other` || err != nil {
		t.Fatalf("removed: %q, %v", v, err)
	}
}

func TestPathDirsExpandsBothForms(t *testing.T) {
	t.Setenv("MASIR_TEST_DIR", `C:\Users\test\Masir`)
	got := pathDirs(`%MASIR_TEST_DIR%\bin;"C:\Program Files\Masir\bin";$MASIR_TEST_DIR\other`)
	want := []string{
		`C:\Users\test\Masir\bin`,
		`C:\Program Files\Masir\bin`,
		`C:\Users\test\Masir\other`,
	}
	if len(got) != len(want) {
		t.Fatalf("pathDirs = %#v", got)
	}
	for i := range want {
		if !samePath(got[i], want[i]) {
			t.Fatalf("pathDirs[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestCLIStatusFindsMasirOnThePath(t *testing.T) {
	home := t.TempDir()
	old := userHome
	userHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHome = old })

	dir := filepath.Join(home, "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, cliCommand()), []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "app", "bin", cliCommand())
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	st := cliStatusNow(bin)
	if !st.installed || st.ours || !st.onPath {
		t.Fatalf("status = %+v", st)
	}
	if !samePath(st.path, filepath.Join(dir, cliCommand())) {
		t.Fatalf("path = %s", st.path)
	}
}
