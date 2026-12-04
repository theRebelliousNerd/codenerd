package codemodel

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// MaxModuleConfigBytes bounds a TypeScript or package manifest observation.
const MaxModuleConfigBytes = 1 << 20

// ReadRootedModuleConfig reads a regular file within the supplied root.
// Workspace callers apply their admission and secret policy before calling it.
func ReadRootedModuleConfig(root, path string) ([]byte, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fs.ErrPermission
	}
	scope, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer scope.Close()
	info, err := scope.Stat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxModuleConfigBytes {
		return nil, fs.ErrPermission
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
	if !os.SameFile(info, opened) || opened.Size() > MaxModuleConfigBytes {
		return nil, fs.ErrPermission
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxModuleConfigBytes+1))
	if len(data) > MaxModuleConfigBytes {
		return nil, fs.ErrPermission
	}
	return data, err
}
