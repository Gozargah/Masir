package userfs

import (
	"bytes"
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

// ErrNotUndone is a WriteTogether that failed and couldn't put everything back either. The
// journal is still there for the next RecoverTogether.
var ErrNotUndone = errors.New("the change is only partly undone")

// rename is Rename, except in tests.
var rename = Rename

// WriteTogether saves files as one change: all of them, or none. journal is where it keeps
// what they held until the last one is saved. A process that dies in between leaves it, and
// RecoverTogether then puts everything back.
func WriteTogether(journal string, files []File) error {
	if len(files) == 0 {
		return nil
	}
	if err := RecoverTogether(journal); err != nil { // one that couldn't be undone then
		return err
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
			err = rename(staged[i], f.Path)
		} else if err = Remove(f.Path); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil {
			return undone(err, journal)
		}
	}
	if err := Remove(journal); err != nil {
		return undone(err, journal)
	}
	return nil
}

func undone(cause error, journal string) error {
	if err := RecoverTogether(journal); err != nil {
		return fmt.Errorf("%w; %w: %w", cause, ErrNotUndone, err)
	}
	return cause
}

// RecoverTogether undoes a WriteTogether that didn't finish. Without a journal there is
// nothing to undo. A file that is as it was is left alone: it may be the one that can't be
// written, which is why there is something to undo.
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
	var failed []error
	for rel, data := range before.Files {
		rel = filepath.FromSlash(rel)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("%s names a file outside its folder", filepath.Base(journal))
		}
		path := filepath.Join(filepath.Dir(journal), rel)
		now, err := ReadFile(path)
		gone := errors.Is(err, fs.ErrNotExist)
		switch {
		case data == nil && gone, data != nil && err == nil && bytes.Equal(now, data):
			continue
		case data == nil:
			err = Remove(path)
		default:
			err = Write(path, data)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("put back %s: %w", rel, err))
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	return Remove(journal)
}
