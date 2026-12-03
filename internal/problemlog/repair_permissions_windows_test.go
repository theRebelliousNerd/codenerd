package problemlog

import (
	"fmt"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func denyLedgerDirectoryCreate(t *testing.T, path string) func() error {
	t.Helper()
	const access = windows.DACL_SECURITY_INFORMATION
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access)
	if err != nil {
		t.Fatalf("read fixture directory DACL: %v", err)
	}
	original, _, err := descriptor.DACL()
	if err != nil {
		t.Fatalf("read fixture DACL entries: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("read fixture token user: %v", err)
	}
	var pin runtime.Pinner
	pin.Pin(user.User.Sid)
	defer pin.Unpin()
	// FILE_WRITE_DATA is FILE_ADD_FILE for directories. Deny this right
	// on the parent only, so the existing ledger and lock remain accessible.
	restricted, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_WRITE_DATA,
		AccessMode:        windows.DENY_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}}, original)
	if err != nil {
		t.Fatalf("build fixture directory deny ACE: %v", err)
	}
	restored := false
	restore := func() error {
		if restored {
			return nil
		}
		err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, original, nil)
		runtime.KeepAlive(descriptor)
		if err != nil {
			return fmt.Errorf("restore fixture directory DACL: %w", err)
		}
		restored = true
		return nil
	}
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Error(err)
		}
	})
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, restricted, nil); err != nil {
		t.Fatalf("deny file creation in fixture directory: %v", err)
	}
	return restore
}
