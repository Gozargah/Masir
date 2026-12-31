//go:build unix

package linuxroutes

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
)

func TestEverybodyCanReadTheNote(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	m, _ := newFake(t)
	m.notes = t.TempDir()
	m.noteProblem(errors.New("refused"))
	fi, err := os.Stat(filepath.Join(m.notes, leftover.ReplyMarkNote))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("%v, %v", fi, err)
	}
}
