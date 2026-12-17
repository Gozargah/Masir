//go:build !windows

package server

import (
	"errors"
	"os"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// platformPrivilegedUpdateDir stages beside the service's own copy of masir, where only
// root can write, readable by the user so the CLI can install from it.
func platformPrivilegedUpdateDir(uid int, target string) (string, error) {
	dirs := privilegedUpdateDirs(uid, target)
	for _, d := range dirs {
		if err := paths.EnsureRootDir(d, 0, 0o755); err != nil {
			return "", err
		}
	}
	return dirs[len(dirs)-1], nil
}

func (s *Server) newDesktopStaging() (string, error) {
	base := s.updateDir(s.dir, "desktop-import")
	if base == "" {
		return "", errors.New("no protected staging directory")
	}
	return os.MkdirTemp(base, "payload-")
}
func openDesktopComponent(path string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
}
