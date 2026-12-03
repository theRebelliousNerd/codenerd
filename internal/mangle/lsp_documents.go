package mangle

import (
	"encoding/json"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func windowsDrivePath(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// FileURI encodes an absolute filesystem path as a local LSP file URI.
func FileURI(filename string) string {
	if windowsDrivePath(filename) {
		drive := strings.ToUpper(filename[:1]) + ":"
		suffix := path.Clean(strings.ReplaceAll(filename[2:], `\`, "/"))
		return (&url.URL{Scheme: "file", Path: "/" + drive + suffix}).String()
	}
	slashed := filepath.ToSlash(filename)
	if runtime.GOOS == "windows" && strings.HasPrefix(slashed, "//") {
		host, share, ok := strings.Cut(strings.TrimPrefix(slashed, "//"), "/")
		if ok && host != "" && share != "" {
			return (&url.URL{Scheme: "file", Host: host, Path: path.Clean("/" + share)}).String()
		}
	}
	if !strings.HasPrefix(slashed, "/") {
		return ""
	}
	return (&url.URL{Scheme: "file", Path: path.Clean(slashed)}).String()
}

func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Opaque != "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, "/") || strings.ContainsRune(u.Path, 0) {
		return ""
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		if runtime.GOOS != "windows" || u.Port() != "" || u.Path == "/" {
			return ""
		}
		return filepath.FromSlash("//" + u.Host + path.Clean(u.Path))
	}
	if runtime.GOOS == "windows" && windowsDrivePath(u.Path[1:]) {
		drive := strings.ToUpper(u.Path[1:2]) + ":"
		suffix := path.Clean(strings.ReplaceAll(u.Path[3:], `\`, "/"))
		return filepath.FromSlash(drive + suffix)
	}
	if runtime.GOOS == "windows" && strings.HasPrefix(u.Path, "//") {
		return filepath.FromSlash(u.Path)
	}
	return filepath.FromSlash(path.Clean(u.Path))
}

// CanonicalFileURI normalizes a local file URI for document identity.
func CanonicalFileURI(uri string) string {
	return FileURI(uriToPath(uri))
}

// OpenDocument opens or updates a document.
func (s *LSPServer) OpenDocument(uri, content string, version int) {
	uri = CanonicalFileURI(uri)
	if uri == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setDocumentLocked(uri, content, version, true)
}

func (s *LSPServer) indexWorkspaceDocument(uri, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.documents[uri]; existing == nil || !existing.editorOpen {
		s.setDocumentLocked(uri, content, 1, false)
	}
}

func (s *LSPServer) setDocumentLocked(uri, content string, version int, editorOpen bool) {
	if prior := s.documents[uri]; prior != nil {
		if prior.Content == content {
			prior.Version = version
			prior.editorOpen = editorOpen
			return
		}
		s.clearFileEntriesLocked(uriToPath(uri))
	}
	doc := &Document{
		URI: uri, Version: version, Content: content,
		Lines: strings.Split(content, "\n"), editorOpen: editorOpen,
		symbols: make(map[int][]lspOccurrence),
	}
	s.documents[uri] = doc
	s.indexDocumentLocked(doc)
}

// CloseDocument removes a document from the server.
func (s *LSPServer) CloseDocument(uri string) {
	uri = CanonicalFileURI(uri)
	if uri == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeDocumentLocked(uri)
}

func (s *LSPServer) closeDocumentLocked(uri string) {
	delete(s.documents, uri)
	s.clearFileEntriesLocked(uriToPath(uri))
}

func isDocumentNotification(method string) bool {
	switch method {
	case "textDocument/didOpen", "textDocument/didChange", "textDocument/didClose":
		return true
	}
	return false
}

// handleDocumentNotification returns whether the editor update was accepted.
// Only accepted notifications publish diagnostics.
func (s *LSPServer) handleDocumentNotification(req LSPRequest) bool {
	var params struct {
		TextDocument struct {
			URI     string  `json:"uri"`
			Text    *string `json:"text"`
			Version *int    `json:"version"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Text  *string         `json:"text"`
			Range json.RawMessage `json:"range"`
		} `json:"contentChanges"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return false
	}
	uri := CanonicalFileURI(params.TextDocument.URI)
	if uri == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.documents[uri]
	isOpen := current != nil && current.editorOpen
	switch req.Method {
	case "textDocument/didOpen":
		if isOpen || params.TextDocument.Text == nil || params.TextDocument.Version == nil {
			return false
		}
		s.setDocumentLocked(uri, *params.TextDocument.Text, *params.TextDocument.Version, true)
	case "textDocument/didChange":
		if !isOpen || params.TextDocument.Version == nil || *params.TextDocument.Version <= current.Version ||
			len(params.ContentChanges) == 0 {
			return false
		}
		for _, change := range params.ContentChanges {
			// This server advertises full synchronization.
			if change.Text == nil || len(change.Range) != 0 {
				return false
			}
		}
		last := params.ContentChanges[len(params.ContentChanges)-1]
		s.setDocumentLocked(uri, *last.Text, *params.TextDocument.Version, true)
	case "textDocument/didClose":
		if !isOpen {
			return false
		}
		s.closeDocumentLocked(uri)
	default:
		return false
	}
	return true
}
