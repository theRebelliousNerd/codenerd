// Package corpusoutput stages offline corpus files beside their destination.
package corpusoutput

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codenerd/internal/atomicfile"
)

// Publish replaces an offline seed only after prepare has built and closed a
// complete candidate. SQLite sidecars are rejected. Callers must keep writers
// of the destination quiescent while rebuilding it.
func Publish(ctx context.Context, destination string, prepare func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	existing := false
	if info, err := os.Lstat(destination); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("corpus destination is not a regular file: %s", destination)
		}
		mode = info.Mode().Perm()
		existing = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkSidecars(destination); err != nil {
		return err
	}
	dir := filepath.Dir(destination)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	makeStage := os.MkdirTemp
	// A first seed can publish only while its name is still free.
	publish := publishNew
	if existing {
		makeStage = atomicfile.CreatePrivateStagingDir
		publish = atomicfile.ReplacePrivateStage
	}
	stageDir, err := makeStage(dir, ".corpus-build-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	stage := filepath.Join(stageDir, "candidate.db")
	if err := prepare(stage); err != nil {
		return err
	}
	if err := checkSidecars(stage); err != nil {
		return err
	}
	if err := checkSidecars(destination); err != nil {
		return err
	}
	f, err := os.OpenFile(stage, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open built corpus: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		_ = f.Close()
		return fmt.Errorf("staged corpus is empty or not a regular file")
	}
	err = errors.Join(f.Sync(), f.Close())
	if err != nil {
		return fmt.Errorf("sync built corpus: %w", err)
	}
	if err := os.Chmod(stage, mode); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publish(stage, destination); err != nil {
		return fmt.Errorf("publish corpus: %w", err)
	}
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	return nil
}

func checkSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sidecar := path + suffix
		if _, err := os.Lstat(sidecar); err == nil {
			return fmt.Errorf("SQLite sidecar exists for offline seed: %s", sidecar)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// BuildSQLite creates, populates, checks, and closes a new SQLite seed before
// exposing it. The constructor should limit connection use to one connection.
func BuildSQLite(ctx context.Context, destination string, open func(string) (*sql.DB, error), fill func(*sql.DB) error) error {
	return Publish(ctx, destination, func(stage string) (err error) {
		db, err := open(stage)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		if err := fill(db); err != nil {
			return err
		}
		var mode string
		// Returning to rollback mode checkpoints a staged WAL, and querying
		// the result distinguishes successful transition from a busy database.
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil {
			return fmt.Errorf("finalize corpus journal: %w", err)
		}
		if !strings.EqualFold(mode, "delete") {
			return fmt.Errorf("finalize corpus journal: got mode %q, want delete", mode)
		}
		var integrity string
		if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
			return fmt.Errorf("verify staged corpus: %w", err)
		}
		if integrity != "ok" {
			return fmt.Errorf("verify staged corpus: %s", integrity)
		}
		return nil
	})
}
