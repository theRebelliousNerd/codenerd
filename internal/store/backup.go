package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"

	"codenerd/internal/atomicfile"
	"codenerd/internal/logging"
	"codenerd/internal/sqlitepath"
)

// CreateBackup writes a unique, standalone SQLite snapshot beside dbPath.
func CreateBackup(dbPath string) (string, error) {
	timer := logging.StartTimer(logging.CategoryStore, "CreateBackup")
	defer timer.Stop()

	stageDir, staged, err := stageSQLiteSnapshot(dbPath, dbPath)
	if err != nil {
		return "", fmt.Errorf("create database backup: %w", err)
	}
	defer os.RemoveAll(stageDir)

	suffix := strings.TrimPrefix(filepath.Base(stageDir), backupStagePrefix)
	backupPath := dbPath + ".backup_" + time.Now().Format("20060102_150405") + "_" + suffix
	// Exclusive publication keeps two callers from clobbering a completed
	// snapshot, even if their timestamps collide.
	if err := atomicfile.PublishNew(staged, backupPath); err != nil {
		return "", fmt.Errorf("publish database backup: %w", err)
	}
	logging.Store("Database backup created: %s", backupPath)
	return backupPath, nil
}

// RestoreBackup validates the incoming SQLite snapshot before changing the
// destination. For a live SQLite database, the online backup transaction
// coordinates other handles through SQLite itself. Replacing a corrupt file
// requires exclusive control and no journal sidecars.
func RestoreBackup(dbPath, backupPath string) error {
	timer := logging.StartTimer(logging.CategoryStore, "RestoreBackup")
	defer timer.Stop()

	backup, err := os.Stat(backupPath)
	if err != nil {
		return fmt.Errorf("inspect backup for restore: %w", err)
	}
	if backup.Size() == 0 {
		return fmt.Errorf("empty backup file: %s", backupPath)
	}
	if current, err := os.Stat(dbPath); err == nil && os.SameFile(backup, current) {
		return fmt.Errorf("backup and restore destination identify the same file: %s", dbPath)
	}

	stageDir, staged, err := stageSQLiteSnapshot(backupPath, dbPath)
	if err != nil {
		return fmt.Errorf("prepare restore: %w", err)
	}
	defer os.RemoveAll(stageDir)

	destination, err := os.Lstat(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		if err := checkRestoreSidecars(dbPath); err != nil {
			return err
		}
		if err := atomicfile.PublishNew(staged, dbPath); err != nil {
			return fmt.Errorf("restore missing database: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect restore destination: %w", err)
	}

	// Existing symlinks can still refer to live SQLite databases, as before.
	// Replacing an invalid link target by renaming onto the link would
	// change which file the caller owns, so only regular files may be
	// recovered by physical replacement.
	invalid, err := restoreSQLiteTransaction(staged, dbPath)
	if !invalid {
		return err
	}
	if !destination.Mode().IsRegular() {
		return fmt.Errorf("replace invalid database: %w", err)
	}
	if err := checkRestoreSidecars(dbPath); err != nil {
		return err
	}
	current, err := os.Lstat(dbPath)
	if err != nil {
		return fmt.Errorf("recheck invalid restore destination: %w", err)
	}
	if !os.SameFile(destination, current) || !destination.ModTime().Equal(current.ModTime()) || destination.Size() != current.Size() {
		return fmt.Errorf("restore destination changed: %s", dbPath)
	}
	if err := os.Chmod(staged, destination.Mode().Perm()); err != nil {
		return fmt.Errorf("preserve database permissions: %w", err)
	}
	if err := atomicfile.ReplacePrivateStage(staged, dbPath); err != nil {
		return fmt.Errorf("replace invalid database: %w", err)
	}
	return nil
}

const backupStagePrefix = ".sqlite-snapshot-"

func stageSQLiteSnapshot(source, destination string) (stageDir, staged string, resultErr error) {
	info, err := os.Stat(source)
	if err != nil {
		return "", "", fmt.Errorf("inspect SQLite source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("SQLite source is not a regular file: %s", source)
	}

	dir, err := atomicfile.CreatePrivateStagingDir(filepath.Dir(destination), backupStagePrefix+"*")
	if err != nil {
		return "", "", fmt.Errorf("create snapshot staging directory: %w", err)
	}
	defer func() {
		if resultErr != nil {
			_ = os.RemoveAll(dir)
		}
	}()

	staged = filepath.Join(dir, "snapshot.db")
	file, err := os.OpenFile(staged, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", fmt.Errorf("create snapshot file: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", "", fmt.Errorf("close new snapshot file: %w", err)
	}

	if err := writeSQLiteSnapshot(source, staged); err != nil {
		return "", "", err
	}
	file, err = os.OpenFile(staged, os.O_RDWR, 0)
	if err != nil {
		return "", "", fmt.Errorf("open completed snapshot: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return "", "", fmt.Errorf("sync completed snapshot: %w", err)
	}
	return dir, staged, nil
}

func writeSQLiteSnapshot(source, stage string) (resultErr error) {
	dst, err := openBackupSQLite(stage, "rw")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, dst.Close()) }()
	if err := copySQLiteSnapshot(source, dst); err != nil {
		return err
	}
	var integrity string
	if err := dst.QueryRow("PRAGMA quick_check(1)").Scan(&integrity); err != nil {
		return fmt.Errorf("validate SQLite snapshot: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("invalid SQLite snapshot: %s", integrity)
	}
	return nil
}

func restoreSQLiteTransaction(source, destination string) (invalid bool, resultErr error) {
	dst, err := openBackupSQLite(destination, "rw")
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, dst.Close()) }()
	var version int
	if err := dst.QueryRow("PRAGMA schema_version").Scan(&version); err != nil {
		var sqliteErr sqlite3.Error
		invalid := errors.As(err, &sqliteErr) && (sqliteErr.Code == sqlite3.ErrNotADB || sqliteErr.Code == sqlite3.ErrCorrupt)
		return invalid, fmt.Errorf("inspect SQLite restore destination: %w", err)
	}
	return false, copySQLiteSnapshot(source, dst)
}

func openBackupSQLite(path, mode string) (*sql.DB, error) {
	// SQLite's Windows VFS derives WAL/SHM names from the spelling passed
	// to open. A file symlink or 8.3 name can otherwise attach a live copy
	// or restore to different sidecars from the physical database writer.
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve SQLite database %s: %w", path, err)
	}
	info, err := os.Stat(physical)
	if err != nil {
		return nil, fmt.Errorf("inspect SQLite database %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("SQLite database is not a regular file: %s", path)
	}
	if path != physical {
		if err := checkAliasSidecars(path, physical); err != nil {
			return nil, err
		}
	}
	dsn, err := sqlitepath.URI(physical, "mode="+mode)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	// The pragma profile must leave the source/destination journal mode
	// alone. SQLite's online backup transaction handles either mode.
	ApplyDefaultPragmas(db, ProfileReadOnly)
	return db, nil
}

func copySQLiteSnapshot(source string, dst *sql.DB) (resultErr error) {
	src, err := openBackupSQLite(source, "ro")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, src.Close()) }()
	ctx := context.Background()
	srcConn, err := src.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connect SQLite snapshot source: %w", err)
	}
	defer srcConn.Close()
	dstConn, err := dst.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connect SQLite snapshot destination: %w", err)
	}
	defer dstConn.Close()

	err = srcConn.Raw(func(sourceDriver any) error {
		return dstConn.Raw(func(destinationDriver any) error {
			sourceSQLite := sourceDriver.(*sqlite3.SQLiteConn)
			destinationSQLite := destinationDriver.(*sqlite3.SQLiteConn)
			backup, err := destinationSQLite.Backup("main", sourceSQLite, "main")
			if err != nil {
				return err
			}
			done, err := backup.Step(-1)
			finishErr := backup.Finish()
			if err == nil && !done {
				// With all pages requested, a non-final step indicates
				// SQLITE_BUSY/LOCKED. Do not report a partial snapshot.
				err = errors.New("SQLite snapshot unavailable because a database is busy or locked")
			}
			return errors.Join(err, finishErr)
		})
	})
	if err != nil {
		return fmt.Errorf("copy SQLite snapshot: %w", err)
	}
	return nil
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

func checkRestoreSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sidecar := path + suffix
		if _, err := os.Lstat(sidecar); err == nil {
			return fmt.Errorf("cannot replace database with SQLite sidecar present: %s", sidecar)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect SQLite sidecar: %w", err)
		}
	}
	return nil
}
