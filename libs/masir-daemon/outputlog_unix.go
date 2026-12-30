//go:build !windows

package daemon

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
)

// serviceLog is where launchd, OpenRC, FreeBSD's rc.d and the app's root daemon send the
// daemon's output. Under systemd there is no such file: the service's output goes to the journal.
const serviceLog = "/var/log/masird.log"

// maxOutputLog is how much of the daemon's output is kept from one start to the next.
const maxOutputLog = 1 << 20

// tidyOutput makes the log this process writes private, and empties it when it is an
// older version's, another account's or has grown too big. The daemon does it, rather than whoever starts
// it, because installing, updating and the app's root start all end in a daemon starting.
// It reports whether what was written so far is gone.
func tidyOutput(dir string, id identity.Identity) (cut bool) {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		for _, path := range []string{serviceLog, filepath.Join(dir, "masird.log")} {
			c, err := tidyOutputLog(f, path, id)
			if err != nil {
				log.Printf("tidy %s: %v", path, err)
			}
			cut = cut || c
		}
	}
	return cut
}

// tidyOutputLog does that for f if it is the log at path. It works on the open file, not
// the path: launchd holds the file open, so a new one in its place would stay empty, and
// root must not follow a path in a directory the person controls.
func tidyOutputLog(f *os.File, path string, id identity.Identity) (cut bool, err error) {
	fi, err := f.Stat()
	if err != nil {
		return false, nil // no output at all, as in a daemon started without one
	}
	at, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, at) {
		return false, nil
	}
	// Older versions left the log readable by everyone, with every connection in it.
	loose := fi.Mode().Perm()&0o077 != 0
	if loose {
		err = f.Chmod(0o600)
	}
	// The log in /var/log is one file for every account's daemon on the machine, so a
	// small private one may be the last account's, and the chown below would hand it over.
	foreign := false
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && id.Privileged {
		foreign = int(st.Uid) != id.UID
	}
	if fi.Size() > 0 && (loose || foreign || fi.Size() > maxOutputLog) {
		if e := f.Truncate(0); e != nil {
			// It keeps its owner, as what it holds is still theirs.
			return false, errors.Join(err, e)
		}
		cut = true
	}
	if id.Privileged {
		// The person still has to be able to read why a start failed, without sudo.
		err = errors.Join(err, f.Chown(id.UID, id.GID))
	}
	// Without O_APPEND the next line would land at the old offset, after a hole.
	_, e := f.Seek(0, io.SeekEnd)
	return cut, errors.Join(err, e)
}
