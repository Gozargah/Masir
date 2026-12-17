package wintun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, Name)
	if err := ensure(dir, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "v1" {
		t.Fatalf("wrote %q", got)
	}
	before, _ := os.Stat(path)
	if err := ensure(dir, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Error("an identical copy must be left alone: it may be loaded")
	}
	if err := ensure(dir, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "v2" {
		t.Fatalf("a different copy should be replaced, got %q", got)
	}
	for _, leftover := range []string{path + ".new", path + ".old"} {
		if _, err := os.Stat(leftover); err == nil {
			t.Errorf("%s left behind", filepath.Base(leftover))
		}
	}
	if err := ensure(dir, nil); err == nil {
		t.Error("a build without the driver must say so")
	}
}

func TestEnsureIgnoresPreexistingNewLink(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "sentinel")
	if err := os.WriteFile(sentinel, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, Name+".new")
	if err := os.Symlink(sentinel, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := ensure(dir, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(sentinel); string(got) != "secret" {
		t.Fatalf("staging followed pre-created .new link: sentinel = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, Name)); string(got) != "v1" {
		t.Fatalf("target = %q, want v1", got)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("pre-created link should be left alone: %v", err)
	}
}

func TestEnsureRefusesLinkedTarget(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "sentinel")
	if err := os.WriteFile(sentinel, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(dir, Name)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := ensure(dir, []byte("v1")); err == nil {
		t.Fatal("expected a linked target to be refused")
	}
	if got, _ := os.ReadFile(sentinel); string(got) != "secret" {
		t.Fatalf("sentinel was modified: %q", got)
	}
}

func TestEnsureRejectsUntrustedDirectory(t *testing.T) {
	dir := t.TempDir()
	ops := portableOps()
	ops.validateDir = func(string) error { return errors.New("user-writable directory") }
	if err := ensureWith(dir, []byte("v1"), ops); err == nil {
		t.Fatal("expected unsafe directory to be refused")
	}
	if _, err := os.Stat(filepath.Join(dir, Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file was written into unsafe directory: %v", err)
	}
}

func TestEnsureRejectsUntrustedExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, Name)
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ops := portableOps()
	read := ops.readExisting
	ops.readExisting = func(p string) ([]byte, bool, error) {
		if p == path {
			return nil, false, errors.New("existing file is user-owned")
		}
		return read(p)
	}
	if err := ensureWith(dir, []byte("v2"), ops); err == nil {
		t.Fatal("expected untrusted existing file to be refused")
	}
	if got, _ := os.ReadFile(path); string(got) != "v1" {
		t.Fatalf("existing file modified: %q", got)
	}
}

func TestEnsureCleansStaleOld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, Name)
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".old", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensure(dir, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "v2" {
		t.Fatalf("target = %q, want v2", got)
	}
	if _, err := os.Stat(path + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .old left behind: %v", err)
	}
}

func TestEnsureRollsBackOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, Name)
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ops := portableOps()
	baseRename := ops.rename
	renames := 0
	ops.rename = func(oldpath, newpath string) error {
		renames++
		if renames == 2 { // staged -> target fails after old was moved aside
			return fmt.Errorf("simulated rename failure")
		}
		return baseRename(oldpath, newpath)
	}
	if err := ensureWith(dir, []byte("v2"), ops); err == nil {
		t.Fatal("expected rename failure")
	}
	if got, _ := os.ReadFile(path); string(got) != "v1" {
		t.Fatalf("old copy not restored: %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != Name {
			t.Errorf("leftover %s after failed install", e.Name())
		}
	}
}

func TestEnsureRejectsDirectoryTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensure(dir, []byte("v1")); err == nil {
		t.Fatal("expected directory target to be refused")
	}
}

// The embedded DLLs are the files from wintun.net, unmodified, as the license requires.
func TestEmbeddedFilesUnchanged(t *testing.T) {
	for file, size := range map[string]int64{"wintun_amd64.dll": 427552, "wintun_arm64.dll": 222488} {
		fi, err := os.Stat(file)
		if err != nil || fi.Size() != size {
			t.Errorf("%s: %v, size %d; want the wintun.net 0.14.1 build (%d bytes)", file, err, fi.Size(), size)
		}
	}
}
