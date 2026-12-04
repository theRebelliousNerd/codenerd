package retrieval

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"codenerd/internal/logging"
	"codenerd/internal/tools"
	"codenerd/internal/workspace"
)

// =============================================================================
// TIERED CONTEXT BUILDER
// =============================================================================

// TieredContextBuilder progressively builds context through 4 tiers.
// This enables efficient context collection for large repositories.
//
// Tier 1 (30%): Explicitly mentioned files from issue text
// Tier 2 (40%): Files matching extracted keywords
// Tier 3 (20%): Import neighbors of Tier 1-2 files
// Tier 4 (10%): Semantic expansion (vector similarity - requires embedding)
type TieredContextBuilder struct {
	retriever *SparseRetriever
	workDir   string

	// mu guards findCache. findFile walks the entire workspace for every
	// unresolved mention, and Tier 1 resolves each mention while Tier 3/4 may
	// ask for the same names again; without the memo a five-mention issue paid
	// five full tree walks.
	mu        sync.RWMutex
	findCache map[string]string

	// semantic is the optional embedding backend for Tier 4. Nil falls back to
	// the definition-scan heuristic.
	semantic SemanticSearcher

	// relevance, when set, judges Tier 2's keyword candidates (relevance.go);
	// a judged probability at or below relevanceDrop leaves the file out.
	relevance     RelevanceJudge
	relevanceDrop float64
	// relevancePool widens the keyword pool the judge sees beyond what Tier 2
	// keeps, so a source file ranked under docs that name every term can
	// rise; relevanceHead bounds each file's head in a question.
	relevancePool int
	relevanceHead int

	// Budget allocation (percentages)
	tier1Budget float64
	tier2Budget float64
	tier3Budget float64
	tier4Budget float64

	// Max files per tier
	maxTier1 int
	maxTier2 int
	maxTier3 int
	maxTier4 int
}

// TieredContextConfig holds configuration for the builder.
type TieredContextConfig struct {
	WorkDir     string
	Retriever   *SparseRetriever
	Tier1Budget float64
	Tier2Budget float64
	Tier3Budget float64
	Tier4Budget float64
	MaxTotal    int

	// Semantic, when set, makes Tier 4 a real vector expansion instead of the
	// definition-scan heuristic. Optional by design: the retriever must work in
	// a session with no embedding backend configured.
	Semantic SemanticSearcher

	// Relevance, when set, judges Tier 2's keyword candidates (relevance.go).
	// RelevanceDrop is the probability at or below which a judged file is
	// left out.
	Relevance     RelevanceJudge
	RelevanceDrop float64
	// RelevancePoolFactor and RelevanceHeadBytes are typesafe.
	// relevance_pool_factor and relevance_head_bytes.
	RelevancePoolFactor int
	RelevanceHeadBytes  int
}

// DefaultTieredContextConfig returns sensible defaults.
func DefaultTieredContextConfig(workDir string) *TieredContextConfig {
	return &TieredContextConfig{
		WorkDir:     workDir,
		Tier1Budget: 0.30,
		Tier2Budget: 0.40,
		Tier3Budget: 0.20,
		Tier4Budget: 0.10,
		MaxTotal:    50,
	}
}

// NewTieredContextBuilder creates a new builder.
func NewTieredContextBuilder(cfg *TieredContextConfig) *TieredContextBuilder {
	if cfg == nil {
		cfg = DefaultTieredContextConfig(".")
	}

	retriever := cfg.Retriever
	if retriever == nil {
		retriever = NewSparseRetriever(DefaultSparseRetrieverConfig(cfg.WorkDir))
	}

	maxTotal := cfg.MaxTotal
	if maxTotal == 0 {
		maxTotal = 50
	}
	// Zero means default, matching MaxTotal above: a bare config with no
	// budgets would otherwise cap every tier at zero and yield an empty
	// context with no error. Only all-zero triggers; an explicit zero on one
	// tier still disables that tier.
	if cfg.Tier1Budget == 0 && cfg.Tier2Budget == 0 && cfg.Tier3Budget == 0 && cfg.Tier4Budget == 0 {
		defaults := DefaultTieredContextConfig(cfg.WorkDir)
		cfg.Tier1Budget, cfg.Tier2Budget, cfg.Tier3Budget, cfg.Tier4Budget =
			defaults.Tier1Budget, defaults.Tier2Budget, defaults.Tier3Budget, defaults.Tier4Budget
	}

	// A nil *EmbeddingSemanticSearcher (no engine) stored in the interface is
	// not nil there; it would read as "embeddings attempted".
	semantic := cfg.Semantic
	if s, ok := semantic.(*EmbeddingSemanticSearcher); ok && s == nil {
		semantic = nil
	}

	return &TieredContextBuilder{
		retriever:     retriever,
		workDir:       cfg.WorkDir,
		findCache:     make(map[string]string),
		semantic:      semantic,
		relevance:     cfg.Relevance,
		relevanceDrop: cfg.RelevanceDrop,
		relevancePool: max(cfg.RelevancePoolFactor, 1),
		relevanceHead: cfg.RelevanceHeadBytes,
		tier1Budget:   cfg.Tier1Budget,
		tier2Budget:   cfg.Tier2Budget,
		tier3Budget:   cfg.Tier3Budget,
		tier4Budget:   cfg.Tier4Budget,
		maxTier1:      int(float64(maxTotal) * cfg.Tier1Budget),
		maxTier2:      int(float64(maxTotal) * cfg.Tier2Budget),
		maxTier3:      int(float64(maxTotal) * cfg.Tier3Budget),
		maxTier4:      int(float64(maxTotal) * cfg.Tier4Budget),
	}
}

// =============================================================================
// CONTEXT FILE
// =============================================================================

// ContextFile represents a file selected for context injection.
type ContextFile struct {
	FilePath        string   `json:"file_path"`
	Tier            int      `json:"tier"`
	RelevanceScore  float64  `json:"relevance_score"`
	SelectionReason string   `json:"selection_reason"`
	Keywords        []string `json:"keywords,omitempty"`
	ImportedBy      []string `json:"imported_by,omitempty"`
	Content         string   `json:"content,omitempty"` // Populated on demand
}

// TieredContext represents the complete context built from all tiers.
type TieredContext struct {
	IssueText string         `json:"issue_text"`
	Keywords  *IssueKeywords `json:"keywords"`
	Files     []ContextFile  `json:"files"`

	// Judged contains explicit, valid Tier 2 relevance verdicts.
	Judged []JudgedFile `json:"judged,omitempty"`

	// Candidates is the ranked Tier 2 keyword evidence, kept alongside the
	// selected files because candidate_file/2 and keyword_hit/3 need the scores
	// and per-keyword counts that ContextFile discards.
	Candidates []CandidateFile `json:"candidates,omitempty"`

	// ResolvedMentions maps each mention from the issue text to the real path it
	// resolved to, so callers can assert file_mentioned against a joinable path
	// rather than the raw spelling.
	ResolvedMentions map[string]string `json:"resolved_mentions,omitempty"`

	// Outcomes is each searching tier's provenance (keyword, semantic): what
	// it searched, with which backend, and whether it finished.
	Outcomes []TierOutcome `json:"outcomes,omitempty"`

	// Statistics
	Tier1Count int `json:"tier1_count"`
	Tier2Count int `json:"tier2_count"`
	Tier3Count int `json:"tier3_count"`
	Tier4Count int `json:"tier4_count"`
	TotalFiles int `json:"total_files"`
}

// =============================================================================
// BUILD CONTEXT
// =============================================================================

// BuildContext builds a tiered context from issue text.
func (b *TieredContextBuilder) BuildContext(ctx context.Context, issueText string) (*TieredContext, error) {
	keywords := ExtractKeywords(issueText)

	tc := &TieredContext{
		IssueText:        issueText,
		Keywords:         keywords,
		Files:            make([]ContextFile, 0),
		ResolvedMentions: make(map[string]string, len(keywords.MentionedFiles)),
	}

	// Track files already added to avoid duplicates
	addedFiles := make(map[string]bool)

	// Tier 1: Explicitly mentioned files
	tier1Files := b.extractMentionedFiles(ctx, keywords, addedFiles, tc.ResolvedMentions)
	tc.Files = append(tc.Files, tier1Files...)
	tc.Tier1Count = len(tier1Files)

	logging.Context("TieredContextBuilder: Tier 1 - %d explicitly mentioned files", tc.Tier1Count)

	// Tier 2: Keyword match files
	tier2Files, candidates, judged, keywordOutcome := b.searchKeywordFiles(ctx, issueText, keywords, addedFiles)
	tc.Judged = judged
	tc.Candidates = candidates
	tc.Outcomes = append(tc.Outcomes, keywordOutcome)
	if keywordOutcome.Status != StatusComplete {
		logging.Context("TieredContextBuilder: Tier 2 %s", keywordOutcome)
	}
	tc.Files = append(tc.Files, tier2Files...)
	tc.Tier2Count = len(tier2Files)

	logging.Context("TieredContextBuilder: Tier 2 - %d keyword match files", tc.Tier2Count)

	// Tier 3: Import neighbors
	tier3Files := b.expandImportGraph(ctx, tc.Files, addedFiles)
	tc.Files = append(tc.Files, tier3Files...)
	tc.Tier3Count = len(tier3Files)

	logging.Context("TieredContextBuilder: Tier 3 - %d import neighbor files", tc.Tier3Count)

	// Tier 4: Semantic expansion
	tier4Files, semanticOutcome := b.semanticExpansion(ctx, issueText, keywords, addedFiles)
	tc.Outcomes = append(tc.Outcomes, semanticOutcome)
	tc.Files = append(tc.Files, tier4Files...)
	tc.Tier4Count = len(tier4Files)

	logging.Context("TieredContextBuilder: Tier 4 - %d semantic expansion files", tc.Tier4Count)

	tc.TotalFiles = len(tc.Files)

	return tc, nil
}

// =============================================================================
// TIER 1: MENTIONED FILES
// =============================================================================

// extractMentionedFiles finds files explicitly mentioned in the issue and
// records each resolution in resolved, so the caller can assert file_mentioned
// against a real workspace path instead of the raw spelling from the issue text.
func (b *TieredContextBuilder) extractMentionedFiles(ctx context.Context, keywords *IssueKeywords, addedFiles map[string]bool, resolved map[string]string) []ContextFile {
	var files []ContextFile

	for _, mentioned := range keywords.MentionedFiles {
		if len(files) >= b.maxTier1 {
			break
		}

		// Try to find the file in the repository
		foundPath := b.findFile(ctx, mentioned)
		if foundPath == "" {
			continue
		}
		if resolved != nil {
			resolved[mentioned] = foundPath
		}

		if addedFiles[foundPath] {
			continue
		}
		addedFiles[foundPath] = true

		files = append(files, ContextFile{
			FilePath:        foundPath,
			Tier:            1,
			RelevanceScore:  1.0,
			SelectionReason: fmt.Sprintf("Explicitly mentioned in issue: %s", mentioned),
		})
	}

	return files
}

// ResolveFile locates a workspace file from a partial path (the exported form of
// findFile). Callers that need to resolve a mention outside a full build — the
// issue seed path, for one — use this so both sides agree on what a mention
// points at.
func (b *TieredContextBuilder) ResolveFile(ctx context.Context, partial string) string {
	return b.findFile(ctx, partial)
}

// findFile attempts to locate a file by partial path.
//
// Results are memoized because the walk is a full workspace traversal, and it
// honors ctx: it used to ignore cancellation entirely, so an expired seed budget
// still paid for every remaining tree walk before returning.
func (b *TieredContextBuilder) findFile(ctx context.Context, partial string) string {
	if partial == "" {
		return ""
	}
	// Existing callers pass a nil context; the cancellation checks below would
	// panic on one, and a resolver is not the place to start being strict.
	if ctx == nil {
		ctx = context.Background()
	}

	b.mu.RLock()
	cached, ok := b.findCache[partial]
	b.mu.RUnlock()
	if ok {
		return cached
	}

	found := b.locateFile(ctx, partial)

	// A miss caused by cancellation is not a real answer; caching it would make
	// the whole session believe the file does not exist.
	if found != "" || ctx.Err() == nil {
		b.mu.Lock()
		if b.findCache == nil {
			b.findCache = make(map[string]string)
		}
		b.findCache[partial] = found
		b.mu.Unlock()
	}
	return found
}

func (b *TieredContextBuilder) locateFile(ctx context.Context, partial string) string {
	mem, err := membershipFor(b.workDir)
	if err != nil {
		logging.Context("TieredContextBuilder: workspace membership unavailable: %v", err)
		return ""
	}

	// Try exact path first. A hit that is not a member (a dependency tree
	// the workspace ignores) is not an answer, even when the file exists.
	fullPath := filepath.Join(b.workDir, partial)
	if st, statErr := os.Stat(fullPath); statErr == nil && !st.IsDir() {
		ok, admErr := mem.Admit(fullPath, false)
		if admErr == nil && ok {
			return fullPath
		}
		return ""
	}

	// Try finding by filename
	var found string
	filepath.Walk(b.workDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || found != "" {
			return err
		}
		if ctx.Err() != nil {
			return filepath.SkipAll
		}
		member, admErr := mem.Admit(path, info.IsDir())
		if admErr != nil {
			return admErr
		}
		if !member || info.IsDir() {
			return nil
		}

		// filepath.Walk yields OS-separated paths while callers write partials with
		// forward slashes, so compare both in slash form. The leading separator
		// keeps the match on a path boundary: a bare suffix test also accepts
		// ".../unnested/alpha.go" for "nested/alpha.go".
		slashPath := filepath.ToSlash(path)
		slashPartial := filepath.ToSlash(partial)
		if slashPath == slashPartial || strings.HasSuffix(slashPath, "/"+slashPartial) {
			found = path
		}
		return nil
	})

	return found
}

// =============================================================================
// TIER 2: KEYWORD MATCHES
// =============================================================================

// searchKeywordFiles uses the SparseRetriever to find keyword matches. It
// returns the selected Tier 2 files, the full ranked candidate list, which
// the caller needs to assert candidate_file/2 and keyword_hit/3 — those carry
// scores and per-keyword counts that ContextFile does not model — and the
// search's outcome. A partial search still ranks the hits it has.
func (b *TieredContextBuilder) searchKeywordFiles(ctx context.Context, request string, keywords *IssueKeywords, addedFiles map[string]bool) ([]ContextFile, []CandidateFile, []JudgedFile, TierOutcome) {
	// The previous revision also called FindRelevantFiles(ctx, "", …) here.
	// With an empty issue text ExtractKeywords yields nothing, so that call
	// ran a whole second keyword sweep of the repository that could only
	// return an empty ranking — pure cost, no candidates. The direct search
	// below already uses the keywords the caller extracted.
	hits, outcome := b.retriever.SearchKeywords(ctx, keywords)

	// Rank the files. With a relevance judge the pool is wider and the judge
	// orders it; the full keyword ranking stays the candidate evidence.
	evidenceLimit := b.maxTier2 * 2
	poolLimit := b.maxTier2 * b.relevancePool
	rankLimit := evidenceLimit
	if b.relevance != nil {
		rankLimit = max(rankLimit, poolLimit)
	}
	ranked := b.retriever.RankFiles(hits, keywords, rankLimit)
	selection := ranked
	var judged []JudgedFile
	if b.relevance != nil && poolLimit > 0 {
		selection, judged = b.judgeTier2(ctx, request, ranked[:min(len(ranked), poolLimit)], addedFiles)
	}
	if evidenceLimit > 0 {
		ranked = ranked[:min(len(ranked), evidenceLimit)]
	}

	var files []ContextFile
	for _, candidate := range selection {
		if len(files) >= b.maxTier2 {
			break
		}

		if addedFiles[candidate.FilePath] {
			continue
		}
		addedFiles[candidate.FilePath] = true

		files = append(files, ContextFile{
			FilePath:        candidate.FilePath,
			Tier:            2,
			RelevanceScore:  candidate.RelevanceScore,
			SelectionReason: fmt.Sprintf("Matches %d keywords: %s", candidate.UniqueKeywords, strings.Join(candidate.Keywords, ", ")),
			Keywords:        candidate.Keywords,
		})
	}

	return files, ranked, judged, outcome
}

// =============================================================================
// TIER 3: IMPORT NEIGHBORS
// =============================================================================

// expandImportGraph adds files that import or are imported by Tier 1-2 files.
func (b *TieredContextBuilder) expandImportGraph(ctx context.Context, existingFiles []ContextFile, addedFiles map[string]bool) []ContextFile {
	if b.maxTier3 <= 0 || ctx.Err() != nil {
		return nil
	}
	mem, err := membershipFor(b.workDir)
	if err != nil {
		logging.Context("TieredContextBuilder: import membership unavailable: %v", err)
		return nil
	}
	// Earlier tiers and import readers can spell the same file through
	// different workspace aliases. Compare physical paths, while preserving
	// display paths in the returned rows.
	seen := make(map[string]bool, len(addedFiles))
	for selected, added := range addedFiles {
		if physical, err := b.importPhysicalPath(ctx, selected); added && err == nil {
			seen[physical] = true
		}
	}
	var newFiles []ContextFile

	// Collect imports for each existing file
	for _, file := range existingFiles {
		if len(newFiles) >= b.maxTier3 || ctx.Err() != nil {
			break
		}

		for _, resolvedPath := range b.importNeighborsWithMembership(file.FilePath, mem) {
			if len(newFiles) >= b.maxTier3 {
				break
			}

			physical, err := b.importPhysicalPath(ctx, resolvedPath)
			if err != nil || seen[physical] || addedFiles[resolvedPath] {
				continue
			}
			seen[physical] = true
			addedFiles[resolvedPath] = true

			newFiles = append(newFiles, ContextFile{
				FilePath:        resolvedPath,
				Tier:            3,
				RelevanceScore:  0.5,
				SelectionReason: fmt.Sprintf("Imported by: %s", filepath.Base(file.FilePath)),
				ImportedBy:      []string{file.FilePath},
			})
		}
	}

	return newFiles
}

// importNeighbors resolves one file's imports to workspace files, dispatching on
// language: Go (go_imports.go), TypeScript/JavaScript and Rust
// (polyglot_imports.go), and Python below. Tier 3 handled Python only, so on a
// Go repository — this one — the whole import tier was empty and the builder's
// 20% import budget went unused.
func (b *TieredContextBuilder) importNeighbors(filePath string) []string {
	mem, err := membershipFor(b.workDir)
	if err != nil {
		return nil
	}
	return b.importNeighborsWithMembership(filePath, mem)
}

// Paths produced by an earlier tier already include the workspace prefix.
// A caller may also supply a bare workspace-relative import seed.
func (b *TieredContextBuilder) importSeedPath(filePath string) string {
	if filepath.IsAbs(filePath) {
		return filePath
	}
	if rel, err := filepath.Rel(b.workDir, filePath); err == nil && filepath.IsLocal(rel) {
		return filePath
	}
	return filepath.Join(b.workDir, filePath)
}

func (b *TieredContextBuilder) importPhysicalPath(ctx context.Context, path string) (string, error) {
	abs, err := filepath.Abs(b.importSeedPath(path))
	if err != nil {
		return "", err
	}
	return tools.ResolveWorkspacePath(ctx, b.workDir, abs)
}

// One refreshed membership serves the whole expansion. Check the seed before
// parsing it and every resolved target before it can spend tier capacity.
func (b *TieredContextBuilder) importNeighborsWithMembership(filePath string, mem *workspace.Membership) []string {
	filePath = b.importSeedPath(filePath)
	if ok, err := mem.Admit(filePath, false); err != nil || !ok {
		return nil
	}
	if strings.EqualFold(filepath.Ext(filePath), ".go") {
		return b.goImportNeighborsWithMembership(filePath, mem)
	}
	var out []string
	if isJSLike(filePath) {
		out = b.jsImportNeighbors(filePath, mem)
	} else if strings.EqualFold(filepath.Ext(filePath), ".rs") {
		out = b.rustImportNeighbors(filePath)
	} else {
		for _, imp := range b.extractImports(filePath) {
			if resolved := b.resolveImport(imp, filePath); resolved != "" {
				out = append(out, resolved)
			}
		}
	}
	members := out[:0]
	for _, path := range out {
		if ok, err := mem.Admit(path, false); err == nil && ok {
			members = append(members, path)
		}
	}
	return members
}

// pyImportPattern matches top-level Python import statements. Package-level
// so every Tier 3 file does not recompile it.
var pyImportPattern = regexp.MustCompile(`^(?:from\s+([a-zA-Z0-9_.]+)\s+import|import\s+([a-zA-Z0-9_.]+))`)

// extractImports extracts import statements from a Python file.
func (b *TieredContextBuilder) extractImports(filePath string) []string {
	file, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer file.Close()

	var imports []string
	scanner := bufio.NewScanner(file)
	// A minified single-line file trips the 64KB default buffer and aborts the
	// whole scan; imports live near the top, so 1MB is ample headroom.
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		matches := pyImportPattern.FindStringSubmatch(line)
		if len(matches) > 0 {
			if matches[1] != "" {
				imports = append(imports, matches[1])
			}
			if matches[2] != "" {
				imports = append(imports, matches[2])
			}
		}
	}

	return imports
}

// resolveImport attempts to resolve a Python import to a file path.
func (b *TieredContextBuilder) resolveImport(importPath, currentFile string) string {
	// Convert import path to potential file paths
	parts := strings.Split(importPath, ".")
	currentDir := filepath.Dir(currentFile)

	// Try relative import first
	candidates := []string{
		filepath.Join(currentDir, strings.Join(parts, string(os.PathSeparator))+".py"),
		filepath.Join(currentDir, strings.Join(parts, string(os.PathSeparator)), "__init__.py"),
	}

	// Try from repo root
	candidates = append(candidates,
		filepath.Join(b.workDir, strings.Join(parts, string(os.PathSeparator))+".py"),
		filepath.Join(b.workDir, strings.Join(parts, string(os.PathSeparator)), "__init__.py"),
	)

	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}

	return ""
}

// =============================================================================
// TIER 4: SEMANTIC EXPANSION
// =============================================================================

// semanticExpansion finds files related to the issue by meaning rather than by
// spelling. It prefers a real embedding pass when one is configured and falls
// back to scanning for symbol definitions otherwise — a fallback, not a
// placeholder: the definition scan is the only thing that works in a session
// with no embedding backend, which is the common case. The outcome records
// the backend attempted and the one whose files were kept, separately.
func (b *TieredContextBuilder) semanticExpansion(ctx context.Context, issueText string, keywords *IssueKeywords, addedFiles map[string]bool) ([]ContextFile, TierOutcome) {
	out := TierOutcome{Tier: TierSemantic, Status: StatusComplete, Reason: ReasonNone, Attempted: BackendDefinitionScan, Used: BackendDefinitionScan}
	if b.semantic != nil && b.maxTier4 > 0 {
		out.Attempted = BackendEmbeddings
		result, err := b.semantic.SimilarFiles(ctx, issueText, b.maxTier4*2)
		out.Eligible, out.Covered = result.Eligible, result.Covered
		switch {
		case err != nil:
			logging.Context("TieredContextBuilder: Tier 4 semantic search failed, falling back to definition scan: %v", err)
			out.Status, out.Reason, out.Detail = StatusPartial, errorReason(err), err.Error()
		default:
			if files := semanticMatchFiles(result.Matches, b.maxTier4, addedFiles); len(files) > 0 {
				out.Used = BackendEmbeddings
				switch {
				case result.Incomplete != "":
					out.Status, out.Reason, out.Detail = StatusPartial, ReasonEmbedIncomplete, result.Incomplete
				case result.Covered < result.Eligible:
					out.Status, out.Reason = StatusPartial, ReasonEmbedPending
					out.Detail = fmt.Sprintf("%d of %d files still being embedded in the background", result.Pending, result.Eligible)
				}
				return files, out
			}
			// No usable match: a result, not a failure. The definition
			// scan still gets its turn.
			out.Reason = ReasonNoSemanticHits
		}
	}

	// Heuristic expansion based on symbol names.
	var files []ContextFile
	var scanErr error

	for _, symbol := range keywords.MentionedSymbols {
		if len(files) >= b.maxTier4 {
			break
		}

		// Search for files defining this symbol
		definitionFiles, err := b.findSymbolDefinitions(ctx, symbol)
		if err != nil && scanErr == nil {
			scanErr = err
		}
		for _, defFile := range definitionFiles {
			if len(files) >= b.maxTier4 {
				break
			}

			if addedFiles[defFile] {
				continue
			}
			addedFiles[defFile] = true

			files = append(files, ContextFile{
				FilePath:        defFile,
				Tier:            4,
				RelevanceScore:  0.3,
				SelectionReason: fmt.Sprintf("May define symbol: %s", symbol),
			})
		}
	}
	if scanErr != nil && out.Status == StatusComplete {
		out.Status, out.Reason, out.Detail = StatusPartial, errorReason(scanErr), scanErr.Error()
	}

	return files, out
}

// definitionKeywords are the language keywords that introduce a definition.
// They are matched literally, not as regexes — see findSymbolDefinitions.
var definitionKeywords = []string{
	"class",     // Python, Java, C++, TS
	"def",       // Python, Ruby
	"func",      // Go, Swift
	"function",  // JS, TS, PHP
	"fn",        // Rust
	"type",      // Go, TS
	"struct",    // Go, Rust, C
	"interface", // Go, TS, Java
	"impl",      // Rust
}

// findSymbolDefinitions searches for files that might define a symbol.
//
// This used to build patterns like "^class Foo" and pass them to
// searchSingleKeyword, which performs a literal byte scan — so it searched for
// a caret character in the source text and matched nothing, ever. Tier 4 was
// silently empty for every symbol.
//
// The patterns are now literal ("class Foo"), and the line-start intent the
// caret was reaching for is applied afterwards against each hit's column,
// which the scanner already reports. The keyword list also covers Go, Rust, JS
// and TS rather than Python alone.
func (b *TieredContextBuilder) findSymbolDefinitions(ctx context.Context, symbol string) ([]string, error) {
	var files []string
	var firstErr error
	seen := make(map[string]bool)

	for _, keyword := range definitionKeywords {
		pattern := keyword + " " + symbol

		res, err := b.retriever.searchSingleKeyword(ctx, pattern)
		hits := res.Hits
		if err != nil && firstErr == nil {
			// The hits it found are still true; the search is not whole.
			firstErr = err
		}

		for _, hit := range hits {
			// A definition sits at the start of its line, allowing for
			// indentation (methods, nested types). Requiring column 1 would
			// drop every method; not checking at all would match the symbol
			// in the middle of an expression.
			if !isLineLeading(hit.Context, pattern) {
				continue
			}
			if !seen[hit.FilePath] {
				seen[hit.FilePath] = true
				files = append(files, hit.FilePath)
			}
		}
	}

	return files, firstErr
}

// isLineLeading reports whether pattern begins the line, ignoring leading
// whitespace and any modifiers that legitimately precede a definition keyword
// (pub, export, async, public, static, ...). Comparison is case-insensitive to
// match the scanner's own case-folding.
func isLineLeading(line, pattern string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	target := strings.ToLower(pattern)

	if strings.HasPrefix(lower, target) {
		return true
	}
	for _, modifier := range definitionModifiers {
		rest := strings.TrimSpace(strings.TrimPrefix(lower, modifier+" "))
		if rest != lower && strings.HasPrefix(rest, target) {
			return true
		}
	}
	return false
}

// definitionModifiers may precede a definition keyword on the same line.
var definitionModifiers = []string{
	"pub", "export", "async", "public", "private", "protected",
	"static", "final", "abstract", "default", "const",
}

// =============================================================================
// CONTEXT HELPERS
// =============================================================================
