package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codenerd/internal/sqlitepath"
)

// prepareOwnedSQLiteSource creates a parent directory for a literal database
// filename. The existing SQLite temporary, memory, and explicit URI forms do
// not name a literal path at this boundary.
func prepareOwnedSQLiteSource(path string) (string, error) {
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return path, nil
	}
	dsn, err := sqlitepath.URI(path, "")
	if err != nil {
		return "", err
	}
	parent, _ := filepath.Split(path)
	if parent != "" {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return "", fmt.Errorf("create database parent directory: %w", err)
		}
	}
	physical, err := ownedSQLiteFilename(path, true)
	if err != nil {
		return "", err
	}
	if physical == path {
		return dsn, nil
	}
	return sqlitepath.URI(physical, "")
}

// ownedSQLiteURI encodes the same WAL filename for aliases of an existing
// file. Raw driver DSNs do not go through this filename boundary.
func ownedSQLiteURI(path, query string, allowMissing bool) (string, error) {
	physical, err := ownedSQLiteFilename(path, allowMissing)
	if err != nil {
		return "", err
	}
	return sqlitepath.URI(physical, query)
}

func ownedSQLiteFilename(path string, allowMissing bool) (string, error) {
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
