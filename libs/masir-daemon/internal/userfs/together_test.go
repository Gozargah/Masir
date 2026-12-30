package userfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "(none)"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWriteTogether(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	journal := at("undo.json")
	if err := os.Mkdir(at("sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"a": "old a", "sub/b": "old b", "empty": ""} {
		if err := os.WriteFile(at(name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want map[string]string) {
		t.Helper()
		for name, data := range want {
			if got := read(t, at(name)); got != data {
				t.Errorf("%s has %q, want %q", name, got, data)
			}
		}
		for _, folder := range []string{dir, at("sub")} {
			entries, _ := os.ReadDir(folder)
			for _, e := range entries {
				if e.Name()[0] == '.' || e.Name() == "undo.json" {
					t.Errorf("%s is left", e.Name())
				}
			}
		}
	}

	old := map[string]string{"a": "old a", "sub/b": "old b", "empty": "", "new": "(none)"}
	files := []File{{at("a"), []byte("new a")}, {at("sub/b"), []byte("new b")}, {at("empty"), []byte("full")}, {at("new"), []byte("n")}}

	// One can't be replaced, whichever that is, and still can't be when the rest is undone.
	t.Cleanup(func() { rename = Rename })
	for _, stuck := range files {
		rename = func(from, to string) error {
			if to == stuck.Path {
				return errors.New("stuck")
			}
			return Rename(from, to)
		}
		if err := WriteTogether(journal, files); err == nil || errors.Is(err, ErrNotUndone) {
			t.Fatalf("%s is stuck: %v", stuck.Path, err)
		}
		check(old)
	}
	rename = Rename

	files[1].Data = nil // removes it
	if err := WriteTogether(journal, files); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"a": "new a", "sub/b": "(none)", "empty": "full", "new": "n"})
	if err := RecoverTogether(journal); err != nil {
		t.Errorf("with nothing to undo: %v", err)
	}
	if err := WriteTogether(journal, []File{{filepath.Join(t.TempDir(), "out"), []byte("x")}}); err == nil {
		t.Error("a file outside the journal's folder can't be put back, and was written")
	}
}

// A process can die after any of the files.
func TestRecoverTogether(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for name, data := range map[string]string{
		"undo.json": `{"files":{"a":"b2xk","was-empty":"","added":null,"not-yet":null}}`, // old
		"a":         "half", "was-empty": "half", "added": "half",
	} {
		if err := os.WriteFile(at(name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecoverTogether(at("undo.json")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a": "old", "was-empty": "", "added": "(none)", "not-yet": "(none)", "undo.json": "(none)"} {
		if got := read(t, at(name)); got != want {
			t.Errorf("%s has %q, want %q", name, got, want)
		}
	}
	if err := os.WriteFile(at("undo.json"), []byte(`{"files":{"../x":"b2xk"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverTogether(at("undo.json")); err == nil {
		t.Error("a journal wrote outside its folder")
	}
}

func TestWhatCouldNotBeUndoneIsUndoneLater(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("a folder's mode doesn't stop a write")
	}
	dir := t.TempDir()
	a, b, journal := filepath.Join(dir, "sub", "a"), filepath.Join(dir, "b"), filepath.Join(dir, "undo.json")
	if err := os.Mkdir(filepath.Dir(a), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rename = Rename; _ = os.Chmod(filepath.Dir(a), 0o700) })
	rename = func(from, to string) error {
		if to == b { // from here on, a can't be written either
			return errors.Join(errors.New("stuck"), os.Chmod(filepath.Dir(a), 0o500))
		}
		return Rename(from, to)
	}
	files := []File{{a, []byte("new")}, {b, []byte("new")}}
	if err := WriteTogether(journal, files); !errors.Is(err, ErrNotUndone) {
		t.Fatalf("got %v", err)
	}
	if err := WriteTogether(journal, files); err == nil {
		t.Error("it went on with the last one half undone")
	}
	_ = os.Chmod(filepath.Dir(a), 0o700)
	if err := RecoverTogether(journal); err != nil || read(t, a) != "old" || read(t, journal) != "(none)" {
		t.Errorf("a has %q, %v", read(t, a), err)
	}
}
