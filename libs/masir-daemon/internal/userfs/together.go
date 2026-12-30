package userfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// File is a file to save: Data replaces what it holds, and nil Data removes it.
type File struct {
	Path string
	Data []byte
}

// undo is what the files of a WriteTogether held before it, by their path from the
// journal's folder. A nil one wasn't there.
type undo struct {
	Files map[string][]byte `json:"files"`
}

// WriteTogether saves files as one change: all of them, or none. journal is where it keeps
// what they held until the last one is saved. A process that dies in between leaves it, and
// RecoverTogether then puts everything back.
func WriteTogether(journal string, files []File) error {
	if len(files) == 0 {
		return nil
	}
	dir := filepath.Dir(journal)
	before := undo{Files: make(map[string][]byte, len(files))}
	for _, f := range files {
		rel, err := filepath.Rel(dir, f.Path)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("%s is outside %s", f.Path, dir)
		}
		old, err := ReadFile(f.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && old == nil {
			old = []byte{}
		}
		before.Files[filepath.ToSlash(rel)] = old
	}
	// A full disk shows here, before anything has changed: the new content is on it when the
	// first file is replaced.
	staged := make([]string, len(files))
	defer func() {
		for _, tmp := range staged {
			if tmp != "" {
				_ = Remove(tmp) // no-op after a successful rename
			}
		}
	}()
	for i, f := range files {
		if f.Data == nil {
			continue
		}
		tmp, err := stage(f.Path, f.Data, true)
		if err != nil {
			return err
		}
		staged[i] = tmp
	}
	raw, err := json.Marshal(before)
	if err != nil {
		return err
	}
	if err := Write(journal, raw); err != nil {
		return err
	}
	for i, f := range files {
		if f.Data != nil {
			err = Rename(staged[i], f.Path)
		} else if err = Remove(f.Path); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil {
			return errors.Join(err, RecoverTogether(journal))
		}
	}
	if err := Remove(journal); err != nil {
		return errors.Join(err, RecoverTogether(journal))
	}
	return nil
}

// RecoverTogether undoes a WriteTogether that didn't finish. Without a journal there is
// nothing to undo.
func RecoverTogether(journal string) error {
	raw, err := ReadFile(journal)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var before undo
	if err := json.Unmarshal(raw, &before); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(journal), err)
	}
	for rel, data := range before.Files {
		rel = filepath.FromSlash(rel)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("%s names a file outside its folder", filepath.Base(journal))
		}
		path := filepath.Join(filepath.Dir(journal), rel)
		if data != nil {
			err = Write(path, data)
		} else if err = Remove(path); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil {
			return fmt.Errorf("put back %s: %w", rel, err)
		}
	}
	return Remove(journal)
}
