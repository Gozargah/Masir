package server

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func desktopStagingTestAllowed() bool { return windows.GetCurrentProcessToken().IsElevated() }
func TestDesktopStagingUsesAdminOwnershipAndProtectedDACL(t *testing.T) {
	sa, err := desktopSecurityAttributes()
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sa.SecurityDescriptor.Owner()
	if err != nil {
		t.Fatal(err)
	}
	if !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		t.Fatal("staging owner is not Administrators")
	}
	control, _, err := sa.SecurityDescriptor.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("staging inherits user ACL entries")
	}
	acl, _, err := sa.SecurityDescriptor.DACL()
	if err != nil || acl == nil {
		t.Fatal("staging has no restrictive DACL")
	}
}

func TestPrivilegedUpdateStagingGrantsServedUserReadExecuteOnly(t *testing.T) {
	const sid = "S-1-5-21-1234567890-1234567890-1234567890-1001"
	sddl, err := privilegedUpdateSDDL(sid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sddl, "(A;OICI;FRFX;;;"+sid+")") {
		t.Fatalf("privileged update SDDL = %q, missing served user read/execute ACE", sddl)
	}
	sa, user, err := privilegedUpdateSecurityAttributes(sid)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedUpdateDir(sa.SecurityDescriptor, user); err != nil {
		t.Fatalf("privileged update staging security check failed: %v", err)
	}
	// The private desktop import staging must remain restricted to SYSTEM/Admins.
	if strings.Contains(desktopStagingSDDL, "FRFX") {
		t.Fatalf("desktop private staging gained a served-user ACE: %q", desktopStagingSDDL)
	}
	if _, err := privilegedUpdateSDDL("not-a-sid"); err == nil {
		t.Fatal("malformed served user SID was accepted")
	}
}
