//go:build windows

package paths

import (
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/windows"
)

const pipe = `\\.\pipe\masir-daemon`

// SocketPath returns the daemon's Windows named pipe endpoint.
func SocketPath() (string, error) { return pipe, nil }

// SocketPathIn ignores dir: the pipe namespace is machine-wide.
func SocketPathIn(string) string { return pipe }

// PrivilegedSocketPath is the same pipe: its access list, not its name, keeps users out.
func PrivilegedSocketPath(int) string { return pipe }

// PrivilegedRunDir is the protected machine directory for privileged logs on
// Windows. It is resolved from the ProgramData known folder (never %ProgramData%
// from the environment, which an elevated manual launch could inherit from the
// user) and created with an Administrators/SYSTEM protected DACL by EnsureRootDir.
var PrivilegedRunDir = filepath.Join(programDataDir(), "masir")

// PrivilegedLogDir is where the privileged daemon serving uid keeps its logs,
// including diagnostics and Xray's error log, inside that protected directory.
func PrivilegedLogDir(uid int) string {
	return filepath.Join(PrivilegedRunDir, strconv.Itoa(uid))
}

// Sockets lists the one pipe a daemon answers on.
func Sockets() ([]string, error) { return []string{pipe}, nil }

func programDataDir() string {
	if p, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT); err == nil && p != "" {
		return p
	}
	return `C:\ProgramData`
}

// EnsureRootDir creates/validates a protected directory on Windows: owner and
// write access are limited to Administrators/SYSTEM, and a reparse point is
// refused. owner and mode are Unix ownership concepts and are not used here.
func EnsureRootDir(dir string, _ int, _ os.FileMode) error {
	return ensureProtectedDirectory(dir)
}
