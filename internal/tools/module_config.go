package tools

import (
	"context"
	"io/fs"
	"os"

	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"
)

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
		// Missing candidates are how nearest-config discovery keeps walking.
		// Check the already-contained resolved path before membership.
		if _, err := os.Lstat(resolved); err != nil {
			return nil, err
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
		return codemodel.ReadRootedModuleConfig(canonical, resolved)
	}
}
