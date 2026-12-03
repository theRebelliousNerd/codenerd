package world

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// nativeScopeRoot supplies the physical spelling of an existing local DOS
// directory for declaration labels. EvalSymlinks can leave an NTFS junction
// root unresolved even though Windows can open its target.
func nativeScopeRoot(root string) string {
	absolute, err := filepath.Abs(root)
	if err != nil || !isDOSScopePath(absolute) {
		return ""
	}
	path, err := windows.UTF16PtrFromString(absolute)
	if err != nil {
		return ""
	}
	handle, err := windows.CreateFile(
		path, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0,
	)
	if err != nil {
		return ""
	}
	dir := os.NewFile(uintptr(handle), absolute)
	defer dir.Close()
	opened, err := dir.Stat()
	if err != nil || !opened.IsDir() {
		return ""
	}

	name := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(
			handle, &name[0], uint32(len(name)), 0,
		)
		if err != nil || n == 0 {
			return ""
		}
		if n >= uint32(len(name)) {
			name = make([]uint16, n+1)
			continue
		}
		physical := strings.TrimPrefix(windows.UTF16ToString(name[:n]), `\\?\`)
		if !isDOSScopePath(physical) {
			return ""
		}
		physical = filepath.Clean(physical)
		if info, err := os.Stat(physical); err == nil && os.SameFile(opened, info) {
			return physical
		}
		return ""
	}
}

func isDOSScopePath(path string) bool {
	volume := filepath.VolumeName(path)
	return len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(path)
}
