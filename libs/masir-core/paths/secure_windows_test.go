//go:build windows

package paths

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestEnsureRootDirProtectsWindowsDirectory(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated Windows fixture")
	}
	dir := filepath.Join(t.TempDir(), "service")
	if err := EnsureRootDir(dir, 0, 0o700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkProtectedSecurity(sd); err != nil {
		t.Fatalf("protected directory security: %v", err)
	}

	unsafe := filepath.Join(t.TempDir(), "user-owned")
	if err := os.Mkdir(unsafe, 0o755); err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(unsafe, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION, u.User.Sid, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRootDir(unsafe, 0, 0o700); err == nil {
		t.Fatal("accepted an existing user-owned directory")
	}
}
