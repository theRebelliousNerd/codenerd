package codedom_test

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func denyDirectoryEnumeration(t *testing.T, path string) func() {
	t.Helper()
	if _, err := os.ReadDir(path); err != nil {
		t.Fatalf("test directory is initially unreadable: %v", err)
	}
	const access = windows.DACL_SECURITY_INFORMATION
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access)
	if err != nil {
		t.Fatal(err)
	}
	if descriptor == nil {
		t.Fatal("test directory has no security descriptor")
	}
	original, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Deny only enumeration on this temporary directory. The owner retains
	// WRITE_DAC for recovery and children inherit no new deny entry.
	var pin runtime.Pinner
	pin.Pin(user.User.Sid)
	defer pin.Unpin()
	restricted, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_LIST_DIRECTORY,
		AccessMode:        windows.DENY_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}}, original)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() {
		t.Helper()
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, original, nil); err != nil {
			t.Errorf("restore test directory ACL: %v", err)
		}
		runtime.KeepAlive(descriptor)
	}
	t.Cleanup(restore)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, restricted, nil); err != nil {
		t.Fatalf("deny test directory enumeration: %v", err)
	}
	if _, err := os.ReadDir(path); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("test directory enumeration did not fail with access denied: %v", err)
	}
	return restore
}
