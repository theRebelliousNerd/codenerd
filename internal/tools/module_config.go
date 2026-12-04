package tools

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"
)

const maxModuleConfigBytes = 1 << 20

// CodeDOMModuleConfigReader observes compiler and package configuration within
// the same path, membership and secret boundaries as CodeDOM source reads.
func CodeDOMModuleConfigReader(ctx context.Context, root string, membership *workspace.Membership) codemodel.ModuleConfigReader {
	return func(path string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if IsSecretPath(path) {
			return nil, fs.ErrPermission
		}
		resolved, err := ResolveWorkspacePath(ctx, root, path)
		if err != nil {
			return nil, err
		}
		if IsSecretPath(resolved) {
			return nil, fs.ErrPermission
		}
		canonical, err := CanonicalWorkspaceRoot(root)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(canonical, resolved)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fs.ErrPermission
		}
		scope, err := os.OpenRoot(canonical)
		if err != nil {
			return nil, err
		}
		defer scope.Close()
		info, err := scope.Stat(rel)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > maxModuleConfigBytes {
			return nil, fs.ErrPermission
		}
		for _, candidate := range []string{path, resolved} {
			admitted, err := membership.Admit(candidate, false)
			if err != nil {
				return nil, err
			}
			if !admitted {
				return nil, fs.ErrPermission
			}
		}
		file, err := scope.Open(rel)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if !os.SameFile(info, opened) || opened.Size() > maxModuleConfigBytes {
			return nil, fs.ErrPermission
		}
		data, err := io.ReadAll(io.LimitReader(file, maxModuleConfigBytes+1))
		if len(data) > maxModuleConfigBytes {
			return nil, fs.ErrPermission
		}
		return data, err
	}
}
