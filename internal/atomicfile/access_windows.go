//go:build windows

package atomicfile

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func destinationAccess(path string) (*windows.SECURITY_DESCRIPTOR, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	if err := rejectResourceAttributes(path); err != nil {
		return nil, err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err == nil && sd == nil {
		err = errors.New("destination has no security descriptor")
	}
	return sd, err
}

// Set the file object's DACL directly. The private staging directory is not
// the intended inheritance parent. Reapplying named-object inheritance there
// can replace inherited entries obtained from the actual destination.
func preserveStagedAccess(staged, destination string) error {
	descriptor, err := destinationAccess(destination)
	if err != nil || descriptor == nil {
		return err
	}
	control, _, err := descriptor.Control()
	if err != nil {
		return err
	}
	const access windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION
	flags := access | windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	if control&windows.SE_DACL_PROTECTED != 0 {
		flags = access | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	name, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	if err := windows.SetKernelObjectSecurity(handle, flags, descriptor); err != nil {
		return err
	}
	applied, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, access)
	if err != nil {
		return err
	}
	if err := verifyStagedDACL(descriptor, applied); err != nil {
		return err
	}
	return preserveNamedStreams(staged, destination)
}

// Compare ordered ACEs and the protection bit. Control bookkeeping such
// as SE_DACL_AUTO_INHERITED can change during a native create or security
// update, even when the DACL has identical entries and inheritance policy.
func verifyStagedDACL(expected, actual *windows.SECURITY_DESCRIPTOR) error {
	if actual == nil {
		return errors.New("staged DACL is unavailable")
	}
	wantedControl, _, err := expected.Control()
	if err != nil {
		return err
	}
	actualControl, _, err := actual.Control()
	if err != nil {
		return err
	}
	const policy = windows.SE_DACL_PRESENT | windows.SE_DACL_PROTECTED
	if wantedControl&policy != actualControl&policy {
		return errors.New("staged DACL presence or protection differs from destination")
	}
	if wantedControl&windows.SE_DACL_PRESENT == 0 {
		return nil
	}
	want, _, err := expected.DACL()
	if err != nil {
		return err
	}
	got, _, err := actual.DACL()
	if err != nil {
		return err
	}
	if want == nil && got == nil {
		return nil
	}
	if want == nil || got == nil || want.AceCount != got.AceCount {
		return errors.New("staged DACL entry count differs from destination")
	}
	for i := range uint32(want.AceCount) {
		wantACE, err := aclEntry(want, i)
		if err != nil {
			return err
		}
		gotACE, err := aclEntry(got, i)
		if err != nil {
			return err
		}
		if !bytes.Equal(wantACE, gotACE) {
			return errors.New("staged DACL entry differs from destination")
		}
	}
	return nil
}

func aclEntry(acl *windows.ACL, index uint32) ([]byte, error) {
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, index, &ace); err != nil {
		return nil, err
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(ace)), int(ace.Header.AceSize)), nil
}

func createStagedFile(destination, pattern string) (*os.File, error) {
	descriptor, err := destinationAccess(destination)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(destination)
	if descriptor == nil {
		return os.CreateTemp(dir, pattern)
	}
	attributes := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	var handle windows.Handle
	path, err := createSecureTemp(dir, pattern, func(name *uint16) error {
		var err error
		handle, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	applied, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err == nil {
		err = verifyStagedDACL(descriptor, applied)
	}
	if err == nil {
		err = preserveNamedStreams(path, destination)
	}
	if err != nil {
		_ = file.Close()
		removeTemp(path)
		return nil, err
	}
	return file, nil
}

func createPrivateStagingDir(dir, pattern string) (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return "", err
	}
	attributes := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	return createSecureTemp(dir, pattern, func(name *uint16) error {
		return windows.CreateDirectory(name, attributes)
	})
}

// Security attributes are attached to CREATE_NEW/CreateDirectory, so no
// reader can open a briefly broader object and retain that access.
func createSecureTemp(dir, pattern string, create func(*uint16) error) (string, error) {
	if strings.ContainsAny(pattern, "/\\:") {
		return "", &os.PathError{Op: "create stage", Path: pattern, Err: os.ErrInvalid}
	}
	prefix, suffix := pattern, ""
	if split := strings.LastIndexByte(pattern, '*'); split >= 0 {
		prefix, suffix = pattern[:split], pattern[split+1:]
	}
	for range 16 {
		path := filepath.Join(dir, prefix+rand.Text()+suffix)
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return "", &os.PathError{Op: "create stage", Path: path, Err: err}
		}
		if err := create(name); !errors.Is(err, os.ErrExist) {
			if err == nil {
				return path, nil
			}
			return "", &os.PathError{Op: "create stage", Path: path, Err: err}
		}
	}
	return "", &os.PathError{Op: "create stage", Path: filepath.Join(dir, pattern), Err: os.ErrExist}
}
