//go:build !windows

package main

import (
	"os"
	"strconv"
	"syscall"
)

// preserveOwner keeps a replaced binary owned by whoever owned it before.
func preserveOwner(tmp, dst string) {
	fi, err := os.Stat(dst)
	if err != nil {
		return
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	_ = os.Chown(tmp, int(st.Uid), int(st.Gid))
}

// openLogOf opens the log that the account uid named for its daemon. Root does this at a path
// which that account controls, so only a file of its own counts: it could write to that itself.
func openLogOf(uid, path string) (*os.File, error) {
	// O_NONBLOCK: a pipe put there must not make this wait.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if ok && fi.Mode().IsRegular() && strconv.Itoa(int(st.Uid)) == uid {
			return f, nil
		}
		err = fail("%s isn't a log of uid %s", path, uid)
	}
	f.Close()
	return nil, err
}
