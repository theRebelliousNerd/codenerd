package store

import (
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create database parent directory: %w", err)
	}
	return dsn, nil
}
