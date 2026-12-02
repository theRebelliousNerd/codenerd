//go:build windows

package atomicfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	streamAPI       = windows.NewLazySystemDLL("kernel32.dll")
	findFirstStream = streamAPI.NewProc("FindFirstStreamW")
	findNextStream  = streamAPI.NewProc("FindNextStreamW")
)

type streamData struct {
	size int64
	name [windows.MAX_PATH + 36]uint16
}

func rejectResourceAttributes(path string) error {
	// This query needs READ_CONTROL, the same right used to read the DACL.
	// Request the resource attribute class alone and never set a SACL.
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.ATTRIBUTE_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("inspect destination resource attributes: %w", err)
	}
	if descriptor == nil {
		return nil
	}
	acl, _, err := descriptor.SACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	if acl != nil {
		const resourceAttributeACE = 0x12
		for index := range uint32(acl.AceCount) {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(acl, index, &ace); err != nil {
				return err
			}
			if ace.Header.AceType == resourceAttributeACE {
				return errors.New("destination has security resource attributes that staged replacement cannot preserve")
			}
		}
	}
	return nil
}

func preserveNamedStreams(stage, destination string) error {
	path, err := extendedStreamPath(destination)
	if err != nil {
		return err
	}
	var data streamData
	h, _, callErr := findFirstStream.Call(uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&data)), 0)
	if windows.Handle(h) == windows.InvalidHandle {
		// FindStreamInfoStandard (0) and dwFlags=0 are valid. A file
		// system without stream support reports ERROR_INVALID_PARAMETER.
		if errors.Is(callErr, windows.ERROR_HANDLE_EOF) || errors.Is(callErr, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		return fmt.Errorf("enumerate destination streams: %w", callErr)
	}
	defer windows.FindClose(windows.Handle(h))
	var buffer []byte
	for {
		name := windows.UTF16ToString(data.name[:])
		if name != "::$DATA" {
			stream, ok := strings.CutSuffix(strings.TrimPrefix(name, ":"), ":$DATA")
			if !ok || stream == "" || !strings.HasPrefix(name, ":") || strings.ContainsAny(stream, "\\/:") {
				return fmt.Errorf("unrecognized destination stream name %q", name)
			}
			if buffer == nil {
				buffer = make([]byte, 32<<10)
			}
			if err := copyNamedStream(stage+name, destination+name, data.size, buffer); err != nil {
				return fmt.Errorf("preserve stream %q: %w", stream, err)
			}
		}
		ok, _, callErr := findNextStream.Call(h, uintptr(unsafe.Pointer(&data)))
		if ok == 0 {
			if errors.Is(callErr, windows.ERROR_HANDLE_EOF) {
				return nil
			}
			return fmt.Errorf("continue enumerating destination streams: %w", callErr)
		}
	}
}

func copyNamedStream(stage, source string, size int64, buffer []byte) error {
	newStream, err := os.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	copyErr := func() error {
		name, err := extendedStreamPath(source)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			return err
		}
		old := os.NewFile(uintptr(handle), source)
		defer old.Close()
		// Wrap the file methods to keep each copy bounded to one shared buffer.
		type writer struct{ io.Writer }
		type reader struct{ io.Reader }
		n, err := io.CopyBuffer(writer{newStream}, reader{old}, buffer)
		if err == nil && n != size {
			err = errors.New("source stream changed size during staging")
		}
		return err
	}()
	if copyErr == nil {
		copyErr = newStream.Sync()
	}
	err = errors.Join(copyErr, newStream.Close())
	if err != nil {
		return errors.Join(err, os.Remove(stage))
	}
	return nil
}

func extendedStreamPath(path string) (*uint16, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(path, `\\?\`), strings.HasPrefix(path, `\\.\`):
	case strings.HasPrefix(path, `\\`):
		path = `\\?\UNC\` + path[2:]
	default:
		path = `\\?\` + path
	}
	return windows.UTF16PtrFromString(path)
}
