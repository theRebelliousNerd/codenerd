package sqlitepath

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LiveURI encodes a literal database filename using its physical identity so
// aliases share SQLite's journal sidecars. It refuses a distinct sidecar at
// the requested alias. If allowMissing is true, a missing leaf can be named
// through its existing parent, or left to a caller that provisions its parent.
// LiveURI creates nothing and does not change the supplied SQLite options.
func LiveURI(path, query string, allowMissing bool) (string, error) {
	if err := validateFilename(path); err != nil {
		return "", err
	}
	physical, err := resolveLiveFilename(path, allowMissing)
	if err != nil {
		return "", err
	}
	return URI(physical, query)
}

func resolveLiveFilename(path string, allowMissing bool) (string, error) {
	// SQLite's Windows VFS derives WAL/SHM names from the spelling passed
	// to open. EvalSymlinks also resolves Win32 8.3 name components.
	physical, err := filepath.EvalSymlinks(path)
	switch {
	case err == nil:
		info, err := os.Stat(physical)
		if err != nil {
			return "", fmt.Errorf("inspect SQLite database %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("SQLite database is not a regular file: %s", path)
		}
	case allowMissing && errors.Is(err, os.ErrNotExist):
		// A nonexistent leaf may be created. An existing dangling alias
		// would accidentally create its target instead of the requested file.
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("resolve SQLite database %s: %w", path, errors.Join(err, statErr))
		}
		parent, name := filepath.Split(path)
		if parent == "" {
			parent = "."
		}
		resolvedParent, parentErr := filepath.EvalSymlinks(parent)
		if errors.Is(parentErr, os.ErrNotExist) {
			// Some callers create their directory after building the DSN.
			// No file alias exists yet, and SQLite still owns create policy.
			return path, nil
		}
		if parentErr != nil {
			return "", fmt.Errorf("resolve SQLite database parent %s: %w", parent, parentErr)
		}
		physical = filepath.Join(resolvedParent, name)
	default:
		return "", fmt.Errorf("resolve SQLite database %s: %w", path, err)
	}
	if path != physical {
		if err := checkAliasSidecars(path, physical); err != nil {
			return "", err
		}
	}
	return physical, nil
}

// A previously opened raw alias may already have independent journals. In
// that case the physical filename alone cannot account for its committed data.
func checkAliasSidecars(alias, physical string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sidecar := alias + suffix
		aliased, err := os.Stat(sidecar)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect SQLite alias sidecar: %w", err)
		}
		resolved, err := os.Stat(physical + suffix)
		if err == nil && os.SameFile(aliased, resolved) {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect physical SQLite sidecar: %w", err)
		}
		// Disappearing sidecars are normal when the last writer closes.
		if _, err := os.Stat(sidecar); errors.Is(err, os.ErrNotExist) {
			continue
		}
		return fmt.Errorf("SQLite alias has a separate sidecar: %s", sidecar)
	}
	return nil
}
