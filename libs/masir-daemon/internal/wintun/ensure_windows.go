package wintun

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"golang.org/x/sys/windows"
)

// Ensure puts this build's wintun.dll in dir, the directory of the running executable.
// Only an administrator- or SYSTEM-owned protected directory is accepted, so the
// served user cannot steer the write or replace the DLL before Xray loads it.
func Ensure(dir string) error { return ensureWith(dir, dll, windowsOps()) }

// Load loads this build's wintun.dll from dir, which it creates: a directory beside the
// service's, that only administrators can write to. It is for a masir whose own directory
// isn't like that. Xray asks for the DLL by its name and then gets the loaded one.
func Load(dir string) error {
	if err := geopack.EnsureInstalledDirectory(dir); err != nil {
		return err
	}
	if err := Ensure(dir); err != nil {
		return err
	}
	const loadWithAlteredSearchPath = 0x8 // the DLL's directory instead of ours, for what it needs
	_, err := windows.LoadLibraryEx(filepath.Join(dir, Name), 0, loadWithAlteredSearchPath)
	return err
}

// Windows uses a protected DACL owned by Administrators/SYSTEM, with read access for
// Users so Xray can load the DLL.
const wintunFileSDDL = "O:BAG:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"

func windowsOps() ensureOps {
	return ensureOps{
		validateDir:  validateWindowsDir,
		readExisting: readWindowsDLL,
		createStaged: createWindowsStaged,
		rename:       moveWindowsFile,
		remove:       os.Remove,
	}
}

// validateWindowsDir requires every component from dir up to (but excluding) the
// volume root to be a plain, non-reparse directory owned by Administrators/SYSTEM
// with no write access for anyone else. The volume root itself only needs to be a
// plain directory unless it is also the target directory.
func validateWindowsDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if strings.ContainsRune(abs, 0) {
		return errors.New("invalid path")
	}
	vol := filepath.VolumeName(abs)
	if vol == "" {
		return fmt.Errorf("%s has no volume", dir)
	}
	root := filepath.Clean(vol + string(filepath.Separator))
	cur := filepath.Clean(abs)
	first := true
	for {
		protected := first || !strings.EqualFold(cur, root)
		if err := checkWindowsDir(cur, protected); err != nil {
			return err
		}
		if strings.EqualFold(cur, root) {
			return nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
		first = false
	}
}

func checkWindowsDir(path string, requireProtected bool) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a directory", path)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a reparse point", path)
	}
	if !requireProtected {
		return nil
	}
	if err := checkWindowsSecurity(h); err != nil {
		return fmt.Errorf("%s is not protected from the user: %w", path, err)
	}
	return nil
}

func checkWindowsSecurity(h windows.Handle) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return geopack.CheckInstalledSecurity(sd)
}

func readWindowsDLL(path string) ([]byte, bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, false, nil
		}
		return nil, false, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, false, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return nil, false, fmt.Errorf("%s is not a plain file", path)
	}
	if info.NumberOfLinks != 1 {
		return nil, false, fmt.Errorf("%s has %d links", path, info.NumberOfLinks)
	}
	if err := checkWindowsSecurity(h); err != nil {
		return nil, false, fmt.Errorf("%s is not protected from the user: %w", path, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDLLSize+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxDLLSize {
		return nil, false, fmt.Errorf("%s is unexpectedly large", path)
	}
	return data, true, nil
}

func createWindowsStaged(dir string, data []byte) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(wintunFileSDDL)
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	var lastErr error
	for range 100 {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		path := filepath.Join(dir, Name+".new-"+hex.EncodeToString(random[:]))
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return "", err
		}
		h, err := windows.CreateFile(p, windows.GENERIC_WRITE|windows.READ_CONTROL, 0, &sa,
			windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			lastErr = err
			continue
		}
		if err != nil {
			return "", err
		}
		f := os.NewFile(uintptr(h), path)
		var info windows.ByHandleFileInformation
		err = windows.GetFileInformationByHandle(h, &info)
		if err == nil && info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
			err = errors.New("staged wintun file is not a plain file")
		}
		if err == nil {
			err = checkWindowsSecurity(h)
		}
		if err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("could not create a unique staging file: %w", lastErr)
}

func moveWindowsFile(oldpath, newpath string) error {
	from, err := windows.UTF16PtrFromString(oldpath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(newpath)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}
