//go:build windows

package diagnostics

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// openDiagnostic opens path with FILE_FLAG_OPEN_REPARSE_POINT and rejects a
// reparse point or directory, so a junction/symlink planted at the log or lock
// name cannot redirect the operation. It does not protect against a reparse
// point in a parent component; privileged callers use paths.PrivilegedLogDir,
// whose protected ProgramData directory is validated by paths.EnsureRootDir.
func openDiagnostic(path string, access, disposition uint32) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, disposition, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: path, Err: errors.New("diagnostic path is a reparse point")}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return nil, errors.New("diagnostic log must be a regular file")
	}
	return os.NewFile(uintptr(h), path), nil
}

func openDiagnosticLock(path string) (*os.File, error) {
	return openDiagnostic(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
}

func openDiagnosticRead(path string) (*os.File, error) {
	return openDiagnostic(path, windows.GENERIC_READ, windows.OPEN_EXISTING)
}

func openDiagnosticAppend(path string) (*os.File, error) {
	return openDiagnostic(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
}
