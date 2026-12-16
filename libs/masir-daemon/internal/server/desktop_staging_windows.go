package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"golang.org/x/sys/windows"
)

// UAC's unelevated token belongs to the same account. A user-owned config folder or
// a user-owned object is therefore insufficient, even with an apparently private DACL.
// Use an admin-owned parent, protected DACLs, and Administrators ownership at creation.
const desktopStagingSDDL = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

func securityAttributesFromSDDL(sddl string) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func desktopSecurityAttributes() (*windows.SecurityAttributes, error) {
	return securityAttributesFromSDDL(desktopStagingSDDL)
}

// privilegedUpdateSDDL adds read/execute for the served user so the unelevated CLI can
// run the verified staged binary. The ACE is protected and does not include write,
// delete or permission-change rights; only SYSTEM and Administrators retain full access.
func privilegedUpdateSDDL(sid string) (string, error) {
	user, err := windows.StringToSid(sid)
	if err != nil {
		return "", fmt.Errorf("served user SID: %w", err)
	}
	return "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FRFX;;;" + user.String() + ")", nil
}

func privilegedUpdateSecurityAttributes(sid string) (*windows.SecurityAttributes, *windows.SID, error) {
	user, err := windows.StringToSid(sid)
	if err != nil {
		return nil, nil, fmt.Errorf("served user SID: %w", err)
	}
	sddl, err := privilegedUpdateSDDL(user.String())
	if err != nil {
		return nil, nil, err
	}
	sa, err := securityAttributesFromSDDL(sddl)
	if err != nil {
		return nil, nil, err
	}
	return sa, user, nil
}

func dirSecurity(path string) (*windows.SECURITY_DESCRIPTOR, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return nil, errors.New("protected update path is not a plain directory")
	}
	return windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
}

// ensureProtectedDir creates path with the Administrators-owned protected DACL, or
// verifies an existing directory is a plain directory owned by Administrators/SYSTEM
// without writable entries for anyone else.
func ensureProtectedDir(path string) error {
	sa, err := desktopSecurityAttributes()
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return err
	}
	sd, err := dirSecurity(path)
	if err != nil {
		return err
	}
	return geopack.CheckInstalledSecurity(sd)
}

// checkPrivilegedUpdateDir verifies the update directory is protected, owned by an
// administrator/SYSTEM, has no non-admin write access, and grants the served user
// applicable inheritable read/execute access.
func checkPrivilegedUpdateDir(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	if err := geopack.CheckInstalledSecurity(sd); err != nil {
		return err
	}
	control, _, err := sd.Control()
	if err != nil {
		return err
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("privileged update staging DACL is not protected")
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("privileged update staging has an unrestricted DACL")
	}
	readExec := uint32(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE)
	found := false
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("privileged update staging has an unsupported ACL entry")
		}
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !aceSID.Equals(user) {
			continue
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if uint32(ace.Mask)&readExec != readExec {
			return errors.New("served user cannot read and execute the staged update")
		}
		if ace.Header.AceFlags&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) != (windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE) {
			return errors.New("served user read access is not inheritable to staged files")
		}
		found = true
	}
	if !found {
		return errors.New("privileged update staging does not grant the served user read access")
	}
	return nil
}

// ensurePrivilegedUpdateDir creates or repairs a protected update staging directory
// that grants only the served user read/execute besides SYSTEM/Administrators.
func ensurePrivilegedUpdateDir(path string, sa *windows.SecurityAttributes, user *windows.SID) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return err
	}
	sd, err := dirSecurity(path)
	if err != nil {
		return err
	}
	if err := geopack.CheckInstalledSecurity(sd); err != nil {
		return err
	}
	if checkPrivilegedUpdateDir(sd, user) == nil {
		return nil
	}
	// Repair a directory created by an older daemon whose protected DACL excluded
	// the served user.
	dacl, _, err := sa.SecurityDescriptor.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return err
	}
	sd, err = dirSecurity(path)
	if err != nil {
		return err
	}
	return checkPrivilegedUpdateDir(sd, user)
}

// platformPrivilegedUpdateDir is retained for the shared seam; Windows staging needs
// the served user's SID and is selected through makePrivilegedUpdateDirFor.
func platformPrivilegedUpdateDir(uid int, target string) (string, error) {
	return "", errors.New("privileged Windows update staging needs the served user's SID")
}

func platformPrivilegedUpdateDirFor(id identity.Identity, target string) (string, error) {
	sa, user, err := privilegedUpdateSecurityAttributes(id.SID)
	if err != nil {
		return "", err
	}
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	dirs := []string{
		filepath.Join(base, "masir-updates"),
		filepath.Join(base, "masir-updates", user.String()),
		filepath.Join(base, "masir-updates", user.String(), target),
	}
	for _, dir := range dirs {
		if err := ensurePrivilegedUpdateDir(dir, sa, user); err != nil {
			return "", err
		}
	}
	return dirs[len(dirs)-1], nil
}

func init() {
	makePrivilegedUpdateDirFor = platformPrivilegedUpdateDirFor
}

func (s *Server) newDesktopStaging() (string, error) {
	if !s.id.Privileged {
		return "", errors.New("desktop service import requires elevation")
	}
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	sa, err := desktopSecurityAttributes()
	if err != nil {
		return "", err
	}
	for range 10 {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		dir := filepath.Join(base, "masir-update-"+hex.EncodeToString(random[:]))
		p, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return "", err
		}
		if err := windows.CreateDirectory(p, sa); err == windows.ERROR_ALREADY_EXISTS {
			continue
		} else if err != nil {
			return "", err
		}
		return dir, nil
	}
	return "", errors.New("could not create protected desktop staging")
}
func openDesktopComponent(path string, _ os.FileMode) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa, err := desktopSecurityAttributes()
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
