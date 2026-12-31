// Package startrequest lets a command tell the daemon it is about to start that somebody is
// there to confirm the tunnel, whoever starts the daemon: a service manager passes nothing on.
//
// The request is a file in the served user's directory that the command keeps locked. The
// lock is what counts. The system drops it with the process and at every reboot, so a file
// that a dead command left behind says nothing, and a boot with nobody there is never taken
// for a command.
package startrequest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const name = "start-request.json"

// ErrHeld means that another command is starting the daemon right now.
var ErrHeld = errors.New("another masir command is starting the daemon")

// Request asks for a tunnel on trial: ID ends the trial, Seconds is how long it lasts.
type Request struct {
	ID      string `json:"id"`
	Seconds int    `json:"seconds"`
}

// Path is where the request for the daemon that keeps its files in dir is.
func Path(dir string) string { return filepath.Join(dir, name) }

// Held is a request that counts until Release, or until this process is gone.
type Held struct {
	dir string
	f   *os.File
}

// Hold makes r the request for the next daemon that starts with the files in dir. Root
// hands the file to uid, who owns dir.
func Hold(dir string, uid int, r Request) (*Held, error) {
	if _, live := Live(dir); live {
		return nil, ErrHeld
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Never written through a name that was there already: root does this in a directory
	// somebody else controls.
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	h := &Held{dir: dir, f: f}
	fail := func(err error) (*Held, error) { h.Release(); return nil, err }
	if os.Geteuid() == 0 && uid > 0 {
		if err := f.Chown(uid, -1); err != nil {
			return fail(err)
		}
	}
	if err := json.NewEncoder(f).Encode(r); err != nil {
		return fail(err)
	}
	if ok, err := tryLock(f, true); err != nil || !ok {
		return fail(fmt.Errorf("lock %s: %w", name, errors.Join(err, ErrHeld)))
	}
	return h, nil
}

// Release ends the request. The daemon removes a request it has taken, and then another
// command can have its own in the same place: that one stays.
func (h *Held) Release() {
	path := Path(h.dir)
	held, err := h.f.Stat()
	there, lerr := os.Lstat(path)
	// Before the lock goes: until then no other command replaces the file. os.Root opened
	// it so that Windows removes it all the same.
	if err == nil && lerr == nil && os.SameFile(held, there) {
		_ = os.Remove(path)
	}
	_ = h.f.Close()
}

// Live is the request in dir, if the command that made it still runs.
func Live(dir string) (Request, bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Request{}, false
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return Request{}, false
	}
	defer f.Close() // drops the lock this may have taken
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return Request{}, false
	}
	if free, err := tryLock(f, false); free || err != nil {
		return Request{}, false
	}
	var r Request
	if err := json.NewDecoder(io.LimitReader(f, 4096)).Decode(&r); err != nil || r.ID == "" {
		return Request{}, false
	}
	return r, true
}
