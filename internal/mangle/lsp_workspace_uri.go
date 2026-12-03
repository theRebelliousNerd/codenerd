package mangle

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

func workspaceRelativePath(root, filename string) (string, bool) {
	if root == "" || filename == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, filename)
	return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// setEditorWorkspaceView accepts the editor's explicit workspace root only
// when it names the same physical tree that was indexed.
func (s *LSPServer) setEditorWorkspaceView(raw json.RawMessage) {
	var params struct {
		RootURI string `json:"rootUri"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return
	}
	view := uriToPath(params.RootURI)
	if view == "" {
		return
	}
	s.mu.RLock()
	root, indexedView := s.workspaceRoot, s.indexedWorkspaceView
	s.mu.RUnlock()
	if root == "" || view == root || view == indexedView {
		return
	}
	physical, err := filepath.EvalSymlinks(view)
	if err != nil {
		return
	}
	if rel, ok := workspaceRelativePath(root, physical); !ok || rel != "." {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workspaceRoot == root {
		s.editorWorkspaceView = view
	}
}

func (s *LSPServer) workspaceAliasLocked(filename string) (string, string) {
	for _, view := range []string{s.editorWorkspaceView, s.indexedWorkspaceView} {
		if view != s.workspaceRoot {
			if rel, ok := workspaceRelativePath(view, filename); ok {
				return view, rel
			}
		}
	}
	return "", ""
}

// documentURILocked avoids filesystem lookups in editor updates and queries.
// Only the roots established at indexing and initialization are interchangeable.
func (s *LSPServer) documentURILocked(uri string) string {
	filename := uriToPath(uri)
	if view, rel := s.workspaceAliasLocked(filename); view != "" {
		filename = filepath.Join(s.workspaceRoot, rel)
	}
	return FileURI(filename)
}

func (s *LSPServer) visibleDocumentURI(requestURI, filename string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if view, _ := s.workspaceAliasLocked(uriToPath(requestURI)); view != "" {
		if rel, ok := workspaceRelativePath(s.workspaceRoot, filename); ok {
			filename = filepath.Join(view, rel)
		}
	}
	return FileURI(filename)
}
