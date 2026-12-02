package atomicfile

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsStagedWritePreservesProtectedDestinationDACL(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		write func(string, []byte, os.FileMode) error
	}{
		{"WriteFile", WriteFile},
		{"WriteFilePreservingMode", WriteFilePreservingMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "protected.txt")
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			allow := "(A;;FA;;;" + user.User.Sid.String() + ")"
			stageInheritance := daclFromSDDL(t, "D:P(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FR;;;AU)")
			// Seed the normal inheritance path with a distinguishable DACL.
			if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, stageInheritance, nil); err != nil {
				t.Fatal(err)
			}
			restricted := daclFromSDDL(t, "D:P(D;;FR;;;AN)"+allow)
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
				nil, nil, restricted, nil); err != nil {
				t.Fatal(err)
			}
			want := destinationDACL(t, path)
			if !strings.Contains(want, "D:P") || !strings.Contains(want, "(D;") {
				t.Fatalf("did not install a protected deny entry: %q", want)
			}
			held, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			if err := tc.write(path, []byte("next"), 0o600); err != nil {
				t.Fatal(err)
			}
			checkDestinationDACL(t, path, want)
			if data, err := io.ReadAll(held); err != nil || string(data) != "old" {
				t.Fatalf("old reader got %q, %v", data, err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "next" {
				t.Fatalf("new reader got %q, %v", data, err)
			}
		})
	}
}

func daclFromSDDL(t *testing.T, sddl string) *windows.ACL {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	return dacl
}

func destinationDACL(t *testing.T, path string) string {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if descriptor == nil {
		t.Fatal("file has no security descriptor")
	}
	return descriptor.String()
}

func TestWindowsStreamStageRetainsDestinationDACLBeforeAnyPayload(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	destination := filepath.Join(dir, "private.snapshot")
	if err := os.WriteFile(destination, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := protectTestFile(t, destination, user.User.Sid.String())
	staged, err := CreateTempForReplace(destination, "compressed-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = staged.Close()
		_ = os.Remove(staged.Name())
	}()
	checkDestinationDACL(t, staged.Name(), want)
	if _, err := staged.WriteString("unpublished private bytes"); err != nil {
		t.Fatal(err)
	}
	checkDestinationDACL(t, staged.Name(), want)
	if data, err := os.ReadFile(destination); err != nil || string(data) != "old" {
		t.Fatalf("original changed before publication: %q, %v", data, err)
	}
}

func protectTestFile(t *testing.T, path, sid string) string {
	t.Helper()
	restricted := daclFromSDDL(t, "D:P(D;;FR;;;AN)(A;;FA;;;"+sid+")")
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, restricted, nil); err != nil {
		t.Fatal(err)
	}
	return destinationDACL(t, path)
}

func checkDestinationDACL(t *testing.T, path, expected string) {
	t.Helper()
	want, err := windows.SecurityDescriptorFromString(expected)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyStagedDACL(want, actual); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsStageDACLComparisonChecksProtectionAndEveryACE(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  string
		got   string
		equal bool
	}{
		{"automatic inheritance bookkeeping", "D:P(D;;FR;;;AN)(A;;FA;;;SY)", "D:PAI(D;;FR;;;AN)(A;;FA;;;SY)", true},
		{"lost protection", "D:P(A;;FA;;;SY)", "D:(A;;FA;;;SY)", false},
		{"lost deny", "D:P(D;;FR;;;AN)(A;;FA;;;SY)", "D:P(A;;FA;;;SY)", false},
		{"new grant", "D:P(A;;FA;;;SY)", "D:P(A;;FA;;;SY)(A;;FR;;;AU)", false},
		{"different access mask", "D:P(A;;FA;;;SY)", "D:P(A;;FR;;;SY)", false},
		{"different entry order", "D:P(D;;FR;;;AN)(A;;FA;;;SY)", "D:P(A;;FA;;;SY)(D;;FR;;;AN)", false},
		{"lost inheritance provenance", "D:(A;ID;FR;;;AU)", "D:(A;;FR;;;AU)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := windows.SecurityDescriptorFromString(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			got, err := windows.SecurityDescriptorFromString(tc.got)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyStagedDACL(want, got); (err == nil) != tc.equal {
				t.Fatalf("comparison error = %v, want equality %v", err, tc.equal)
			}
		})
	}
}
