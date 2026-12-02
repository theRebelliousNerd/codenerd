package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"codenerd/internal/atomicfile"
)

// SessionInfo summarises one session folder.
type SessionInfo struct {
	ID     string
	Start  time.Time
	Last   time.Time
	Agents []string // sub-folders: chat, jev, <role>-<id> ...
	Bytes  int64
	Files  int
}

// List returns every session folder, oldest first.
func List(workspace string) ([]SessionInfo, error) {
	return listSessions(context.Background(), workspace, "")
}

func listSessions(ctx context.Context, workspace, sessionFilter string) ([]SessionInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := SessionsDir(workspace)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []SessionInfo
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() || (sessionFilter != "" && e.Name() != sessionFilter) || ValidateID(e.Name()) != nil {
			continue
		}
		info := SessionInfo{ID: e.Name()}
		dir := filepath.Join(root, e.Name())
		first := time.Time{}
		walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err != nil || path == dir {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if filepath.Dir(path) == dir {
					info.Agents = append(info.Agents, d.Name())
				}
				return nil
			}
			info.Files++
			info.Bytes += fi.Size()
			if first.IsZero() || fi.ModTime().Before(first) {
				first = fi.ModTime()
			}
			if fi.ModTime().After(info.Last) {
				info.Last = fi.ModTime()
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
		info.Start = historyStart(ctx, dir)
		if info.Start.IsZero() {
			info.Start = first
		}
		sort.Strings(info.Agents)
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

// historyStart reads created_at from a session's session.json.
func historyStart(ctx context.Context, dir string) time.Time {
	path := filepath.Join(dir, HistoryFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return time.Time{}
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	data, err := io.ReadAll(searchReader{ctx: ctx, reader: f})
	if err != nil {
		return time.Time{}
	}
	var h struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if json.Unmarshal(data, &h) != nil {
		return time.Time{}
	}
	return h.CreatedAt
}

// SearchOptions narrows a search.
type SearchOptions struct {
	// Agent keeps only this role: a folder named exactly Agent or "<Agent>-...".
	Agent string
	// Session keeps only this session id.
	Session string
}

// Hit is one matching line.
type Hit struct {
	Session string
	Agent   string // the folder: chat, coder-ab12, jev ...
	File    string // relative to the agent folder, or session.json
	Turn    int
	Line    string
}

// Search finds every line of every session file that contains text
// (case-insensitive). Long text is stored as arrays of lines, so a hit is a
// real line of what an agent said, was told or ran.
func Search(workspace, text string, opt SearchOptions) ([]Hit, error) {
	return SearchContext(context.Background(), workspace, text, opt)
}

// SearchContext returns hits from readable logs even if some selected paths
// fail. A non-nil error means the scan was incomplete.
func SearchContext(ctx context.Context, workspace, text string, opt SearchOptions) ([]Hit, error) {
	var hits []Hit
	err := VisitSearchHits(ctx, workspace, text, opt, func(hit Hit) error {
		hits = append(hits, hit)
		return nil
	})
	return hits, err
}

// VisitSearchHits reports matching lines in search order, without retaining
// all matches. A visitor error stops the search.
func VisitSearchHits(ctx context.Context, workspace, text string, opt SearchOptions, visit func(Hit) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	needle := strings.ToLower(text)
	if needle == "" {
		return nil
	}
	sessions, err := listSessions(ctx, workspace, opt.Session)
	if err != nil {
		return err
	}
	var issues []error
	var failed int
	note := func(path string, err error) {
		failed++
		if len(issues) < 10 {
			issues = append(issues, fmt.Errorf("%s: %w", path, err))
		}
	}
	for _, s := range sessions {
		root := filepath.Join(SessionsDir(workspace), s.ID)
		walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err != nil {
				note(path, err)
				return nil
			}
			if d.IsDir() {
				if path != root && filepath.Dir(path) == root && !strings.ContainsAny(opt.Agent, "/\\") && !agentMatches(d.Name(), opt.Agent) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".json") || d.Name() == LeaseFile {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			agent, file := ChatFolder, rel
			if dir := filepath.Dir(rel); dir != "." {
				agent, file = dir, d.Name()
			}
			if !agentMatches(agent, opt.Agent) {
				return nil
			}
			tree, err := readSearchDocument(ctx, path, d, transcriptHeader{Session: s.ID, Agent: agent})
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				note(path, err)
				return nil
			}
			w := &searchWalk{needle: needle, session: s.ID, agent: agent, file: file, history: rel == HistoryFile}
			return w.walk(ctx, tree, exchangeTurn(tree), visit)
		})
		if walkErr != nil {
			issues = append(issues, walkErr)
			break
		}
	}
	if failed > 10 {
		issues = append(issues, fmt.Errorf("%d additional paths could not be searched", failed-10))
	}
	if len(issues) == 0 {
		return ctx.Err()
	}
	return errors.Join(issues...)
}

func readSearchDocument(ctx context.Context, path string, entry fs.DirEntry, header transcriptHeader) (any, error) {
	if !entry.Type().IsRegular() {
		return nil, fmt.Errorf("expected a regular session log file")
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := searchReader{ctx: ctx, reader: f}
	tree, err := decodeOrderedReader(reader)
	if err == nil || entry.Name() != TranscriptFile || ctx.Err() != nil {
		return tree, err
	}
	// A legacy append can leave a partial tail. Retry on the same inode,
	// because a transcript writer may have already published a newer one.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	data, err = recoverTranscriptTail(data, header)
	if err != nil {
		return nil, err
	}
	return DecodeOrdered(data)
}

type searchReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r searchReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func agentMatches(folder, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return true
	}
	f := strings.ToLower(folder)
	return f == want || strings.HasPrefix(f, want+"-")
}

type searchWalk struct {
	needle  string
	session string
	agent   string
	file    string
	history bool
	users   int
}

func (w *searchWalk) walk(ctx context.Context, v any, turn int, visit func(Hit) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch t := v.(type) {
	case string:
		for line := range strings.SplitSeq(t, "\n") {
			if strings.Contains(strings.ToLower(line), w.needle) {
				if err := visit(Hit{Session: w.session, Agent: w.agent, File: w.file, Turn: turn, Line: line}); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
		}
	case []any:
		for _, e := range t {
			if err := w.walk(ctx, e, turn, visit); err != nil {
				return err
			}
		}
	case *Object:
		if n, ok := t.Values["turn"].(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				turn = int(i)
			}
		}
		if w.history {
			if role, _ := t.Values["role"].(string); role == "user" {
				w.users++
			}
			if _, ok := t.Values["role"]; ok {
				turn = w.users
			}
		}
		for _, k := range t.Keys {
			if k == "text_encoding" || k == "schema" {
				continue
			}
			if err := w.walk(ctx, t.Values[k], turn, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// exchangeTurn is the turn an exchange file belongs to: its correlation block
// names it, and the lines of the request and response beneath it inherit it.
func exchangeTurn(tree any) int {
	root, ok := tree.(*Object)
	if !ok {
		return 0
	}
	corr, ok := root.Values["correlation"].(*Object)
	if !ok {
		return 0
	}
	if n, ok := corr.Values["turn"].(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return 0
}
