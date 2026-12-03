package codedom_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func denyDirectoryEnumeration(t *testing.T, path string) (func(), bool) {
	t.Helper()
	child := os.Getenv(aclFixtureChild) == t.Name()
	if child {
		reduceACLFixturePrivileges(t)
	}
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
		err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, original, nil)
		runtime.KeepAlive(descriptor)
		if err != nil {
			t.Errorf("restore test directory ACL: %v", err)
			return
		}
		if _, err := os.ReadDir(path); err != nil {
			t.Errorf("restored directory cannot be enumerated: %v", err)
		} else {
			t.Log(aclRestoreWitness)
		}
	}
	t.Cleanup(restore)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, access, nil, nil, restricted, nil); err != nil {
		t.Fatalf("deny test directory enumeration: %v", err)
	}
	if _, err := os.ReadDir(path); errors.Is(err, fs.ErrPermission) {
		t.Log(aclDenialWitness)
		return restore, true
	} else if err != nil || child || !backupPrivilegeEnabled(t) {
		t.Fatalf("test directory enumeration did not fail with access denied: %v", err)
	}
	// The ordinary token bypassed the fixture's deny. Restore its throwaway
	// directory before rerunning only this case with a less privileged token.
	restore()
	runACLFixtureChild(t)
	return nil, false
}

const (
	aclFixtureChild   = "CODENERD_TEST_CODEDOM_ACL_CASE"
	aclFixtureOwner   = "CODENERD_TEST_CODEDOM_ACL_OWNER"
	aclDenialWitness  = "native directory enumeration denied by the fixture ACL"
	aclRestoreWitness = "native directory enumeration recovered after ACL restore"
)

func runACLFixtureChild(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v")
	cmd.Env = append(os.Environ(), aclFixtureChild+"="+t.Name(), aclFixtureOwner+"="+user.User.Sid.String())
	output, err := cmd.CombinedOutput()
	t.Logf("same-user ACL fixture child output:\n%s", output)
	if err != nil || !strings.Contains(string(output), "--- PASS: "+t.Name()+" (") ||
		!strings.Contains(string(output), aclDenialWitness) || !strings.Contains(string(output), aclRestoreWitness) {
		t.Fatalf("ACL fixture child did not prove the registered test and native denial: %v", err)
	}
}

func reduceACLFixturePrivileges(t *testing.T) {
	t.Helper()
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_PRIVILEGES, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if user.User.Sid.String() != os.Getenv(aclFixtureOwner) {
		t.Fatal("ACL fixture child did not retain the parent's user")
	}
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		luid, present, _ := aclFixturePrivilege(t, token, name)
		if present {
			change := windows.Tokenprivileges{
				PrivilegeCount: 1,
				Privileges:     [1]windows.LUIDAndAttributes{{Luid: luid, Attributes: windows.SE_PRIVILEGE_REMOVED}},
			}
			if err := windows.AdjustTokenPrivileges(token, false, &change, 0, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, stillPresent, _ := aclFixturePrivilege(t, token, name); stillPresent {
			t.Fatalf("ACL fixture child still holds %s", name)
		}
	}
	t.Log("ACL fixture child retained the same user and removed backup and restore privileges")
}

func backupPrivilegeEnabled(t *testing.T) bool {
	t.Helper()
	_, _, enabled := aclFixturePrivilege(t, windows.GetCurrentProcessToken(), "SeBackupPrivilege")
	return enabled
}

func aclFixturePrivilege(t *testing.T, token windows.Token, name string) (windows.LUID, bool, bool) {
	t.Helper()
	label, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, label, &luid); err != nil {
		t.Fatal(err)
	}
	var needed uint32
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &needed); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		t.Fatalf("size token privilege query: %v", err)
	}
	blob := make([]byte, needed)
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, &blob[0], needed, &needed); err != nil {
		t.Fatal(err)
	}
	info := (*windows.Tokenprivileges)(unsafe.Pointer(&blob[0]))
	for _, entry := range info.AllPrivileges() {
		if entry.Luid == luid {
			return luid, true, entry.Attributes&windows.SE_PRIVILEGE_ENABLED != 0
		}
	}
	return luid, false, false
}
