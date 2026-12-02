package corpusoutput

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsExistingPrivateCorpusUsesRestrictedCandidateAndSidecars(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	dir := t.TempDir()
	path := filepath.Join(dir, "corpus.db")
	setCorpusDACL(t, dir, "D:P(A;OICI;FA;;;"+sid+")(A;OICI;FR;;;AU)")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	setCorpusDACL(t, path, "D:P(D;;FR;;;AN)(A;;FA;;;"+sid+")")
	want := corpusDACL(t, path)

	var staging string
	stop := errors.New("abort the private preparation")
	err = Publish(t.Context(), path, func(candidate string) error {
		staging = filepath.Dir(candidate)
		for _, file := range []string{candidate, candidate + "-wal", candidate + "-shm"} {
			if err := os.WriteFile(file, []byte("private contents"), 0o600); err != nil {
				return err
			}
			if dacl := corpusDACL(t, file); strings.Contains(dacl, ";;;AU)") || strings.Contains(dacl, ";;;S-1-5-11)") {
				t.Fatalf("private staging artifact %s inherited broader permissions: %q", file, dacl)
			}
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("prepare error = %v", err)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed preparation retained a staging directory: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
		t.Fatalf("failed preparation changed the original: %q, %v", data, err)
	}

	err = Publish(t.Context(), path, func(candidate string) error {
		return os.WriteFile(candidate, []byte("next"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := corpusDACL(t, path); got != want {
		t.Fatalf("published corpus DACL %q, want %q", got, want)
	}
}

func setCorpusDACL(t *testing.T, path, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func corpusDACL(t *testing.T, path string) string {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if descriptor == nil {
		t.Fatal("corpus fixture has no security descriptor")
	}
	raw := descriptor.String()
	_, raw, ok := strings.Cut(raw, "D:")
	if !ok {
		t.Fatal("corpus fixture has no DACL")
	}
	raw = "D:" + raw
	flags, entries, found := strings.Cut(raw, "(")
	if !found {
		return raw
	}
	// Compare all ordered ACE text and the protection marker. Windows can
	// update automatic-inheritance bookkeeping during a rename.
	flags = strings.NewReplacer("AI", "", "AR", "").Replace(flags)
	return flags + "(" + entries
}

func TestWindowsCorpusPublicationPreservesOrdinaryInheritedDACL(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	setCorpusDACL(t, dir, "D:P(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FR;;;AU)")
	path := filepath.Join(dir, "corpus.db")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := corpusDACL(t, path)
	if strings.HasPrefix(want, "D:P") || !strings.Contains(want, ";;;AU)") {
		t.Fatalf("expected an unprotected inherited authenticated-user grant: %s", want)
	}
	err = Publish(t.Context(), path, func(candidate string) error {
		return os.WriteFile(candidate, []byte("next"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := corpusDACL(t, path); got != want {
		t.Fatalf("published inherited DACL %q, want %q", got, want)
	}
}
