//go:build darwin || freebsd || linux

package systemdns

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// lockWait is for whoever restores the DNS after a crash or an update: it has the lock
// for as long as a few commands take. A daemon keeps it while its tunnel runs.
var lockWait = 3 * time.Second

// lockFile takes the lock called name in dir, which only uid can write to. The system
// drops it with the process.
func lockFile(dir, name string, uid int, mode os.FileMode) (func(), error) {
	if err := paths.EnsureRootDir(dir, uid, mode); err != nil {
		return nil, err
	}
	fd, err := unix.Open(filepath.Join(dir, name), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "system-dns-lock")
	fail := func(err error) (func(), error) { f.Close(); return nil, err }
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fail(err)
	}
	if int(st.Uid) != uid || st.Mode&0022 != 0 || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return fail(errors.New("unsafe system DNS lock"))
	}
	for deadline := time.Now().Add(lockWait); ; time.Sleep(20 * time.Millisecond) {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fail(err)
		}
		if !time.Now().Before(deadline) {
			return fail(ErrInUse)
		}
	}
}
