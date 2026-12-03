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
	dsn, err := sqlitepath.LiveURI(path, "", true)
	if err != nil {
		return "", err
	}
	parent, _ := filepath.Split(path)
	if parent != "" {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return "", fmt.Errorf("create database parent directory: %w", err)
		}
	}
	return dsn, nil
}
