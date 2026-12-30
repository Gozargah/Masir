package paths

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const replacedEnv = "MASIR_TEST_REPLACED_EXECUTABLE"

// As an update does it: the file moves away, another takes its name, and that happens twice.
func TestExecutableSurvivesItsReplacement(t *testing.T) {
	if as := os.Getenv(replacedEnv); as != "" {
		for range 2 {
			if err := os.Rename(as, as+".previous"); err != nil {
				t.Skip(err) // Windows may refuse
			}
			if err := os.WriteFile(as, []byte("new"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		got, err := Executable()
		if err != nil {
			t.Fatal(err)
		}
		if real, err := filepath.EvalSymlinks(got); err != nil || real != as {
			t.Fatalf("got %q (%v), want %q", got, err, as)
		}
		return
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, "masir.test")
	if filepath.Ext(os.Args[0]) == ".exe" {
		copied += ".exe"
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	from, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := os.OpenFile(copied, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(to, from); err != nil {
		t.Fatal(err)
	}
	if err := to.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(copied, "-test.run=^TestExecutableSurvivesItsReplacement$")
	cmd.Env = append(os.Environ(), replacedEnv+"="+copied)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
