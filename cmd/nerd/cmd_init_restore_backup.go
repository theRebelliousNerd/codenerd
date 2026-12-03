package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"codenerd/internal/store"
	"github.com/spf13/cobra"
)

var initRestoreBackupCmd = &cobra.Command{
	Use:   "restore-backup <snapshot>",
	Short: "Restore one shard database from a selected migration snapshot",
	Long: `Restore one shard database from a selected migration snapshot in .nerd/shards.
Pass its filename, a workspace-relative path, or an absolute path. The snapshot
name determines the destination. Restoring replaces newer database contents.
Stop other workspace processes before restoring a damaged database.`,
	Args: cobra.ExactArgs(1),
	RunE: runInitRestoreBackup,
}

// The optional suffix comes from the private staging directory. MkdirTemp
// supplies decimal digits on Unix, and Windows uses crypto/rand.Text's
// unpadded base32 alphabet with at least 26 characters.
var migrationSnapshotName = regexp.MustCompile(`^(.+\.db)\.backup_([0-9]{8}_[0-9]{6})(?:_(?:[0-9]+|[A-Z2-7]{26,}))?$`)

func runInitRestoreBackup(cmd *cobra.Command, args []string) error {
	ws, err := resolveCommandWorkspace()
	if err != nil {
		return err
	}
	selection := args[0]
	dir, name := filepath.Split(selection)
	match := migrationSnapshotName.FindStringSubmatch(name)
	if !filepath.IsLocal(name) || len(match) == 0 || strings.HasSuffix(match[1], "_learnings.db") {
		return fmt.Errorf("invalid shard migration snapshot name %q", name)
	}
	if _, err := time.Parse("20060102_150405", match[2]); err != nil {
		return fmt.Errorf("invalid migration snapshot timestamp in %q", name)
	}

	// Anchor both paths to this workspace's shard directory. Resolve existing
	// directory aliases once so the input cannot redirect the sibling target.
	physicalWorkspace, err := filepath.EvalSymlinks(ws)
	if err != nil {
		return fmt.Errorf("resolve workspace directory: %w", err)
	}
	shards := filepath.Join(physicalWorkspace, ".nerd", "shards")
	physicalShards, err := filepath.EvalSymlinks(shards)
	if err != nil {
		return fmt.Errorf("resolve shard directory: %w", err)
	}
	relative, err := filepath.Rel(physicalWorkspace, physicalShards)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		return fmt.Errorf("shard directory is outside the workspace: %s", physicalShards)
	}

	if dir != "" {
		if !filepath.IsAbs(selection) {
			if !filepath.IsLocal(selection) {
				return fmt.Errorf("migration snapshot path is outside the workspace: %s", selection)
			}
			dir = ws + string(os.PathSeparator) + dir
		}
		selectedDir, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("inspect selected snapshot directory: %w", err)
		}
		shardDir, err := os.Stat(physicalShards)
		if err != nil {
			return fmt.Errorf("inspect workspace shard directory: %w", err)
		}
		if !os.SameFile(selectedDir, shardDir) {
			return fmt.Errorf("migration snapshot must be in the workspace shard directory: %s", selection)
		}
	}

	snapshot := filepath.Join(physicalShards, name)
	source, err := os.Lstat(snapshot)
	if err != nil {
		return fmt.Errorf("inspect selected migration snapshot: %w", err)
	}
	if !source.Mode().IsRegular() {
		return fmt.Errorf("migration snapshot must be a regular file: %s", snapshot)
	}
	destination := filepath.Join(physicalShards, match[1])
	current, err := os.Lstat(destination)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect restore destination: %w", err)
	}
	if err == nil && !current.Mode().IsRegular() {
		return fmt.Errorf("restore destination must be a regular file: %s", destination)
	}
	if err := store.RestoreBackup(destination, snapshot); err != nil {
		return fmt.Errorf("restore migration snapshot %q: %w", name, err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Restored "+filepath.Join(ws, ".nerd", "shards", match[1]))
	return nil
}
