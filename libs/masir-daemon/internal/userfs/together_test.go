package userfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
	files := []File{{at("a"), []byte("new a")}, {at("sub/b"), nil}, {at("empty"), []byte("full")}, {at("new"), []byte("n")}}

	// The last one can't be replaced: a folder with something in it is there.
	if err := os.MkdirAll(at("stuck/x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteTogether(journal, append(files, File{at("stuck"), nil})); err == nil {
		t.Fatal("a folder was replaced")
	}
	check(old)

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
