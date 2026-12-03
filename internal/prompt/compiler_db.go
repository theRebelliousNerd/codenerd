package prompt

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"codenerd/internal/embedding"
	"codenerd/internal/logging"
	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"
	"codenerd/internal/store"
)

// loadAtomsFromDB loads atoms from a SQLite database.
func (c *JITPromptCompiler) loadAtomsFromDB(ctx context.Context, db *sql.DB) ([]*PromptAtom, error) {
	if db == nil {
		return nil, nil
	}

	timer := logging.StartTimer(logging.CategoryContext, "JITPromptCompiler.loadAtomsFromDB")
	defer timer.Stop()

	// 1. Load Base Atoms and Context Tags combined via LEFT JOIN
	// Added LIMIT 10000 to prevent memory exhaustion from massive atom corpus
	query := `
		SELECT a.atom_id, a.version, a.content, a.token_count, a.content_hash,
		       a.description, a.content_concise, a.content_min,
		       a.category, a.subcategory, a.importance, a.is_mandatory, a.is_exclusive, a.created_at,
		       t.dimension, t.tag
		FROM (SELECT * FROM prompt_atoms LIMIT 10000) a
		LEFT JOIN atom_context_tags t ON a.atom_id = t.atom_id
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query atoms with tags: %w", err)
	}
	defer rows.Close()

	var atoms []*PromptAtom
	atomMap := make(map[string]*PromptAtom)

	for rows.Next() {
		var atomID, content, contentHash, category string
		var tokenCount, version int
		var importance sql.NullInt64
		var isMandatory bool
		var createdAt time.Time
		var desc, conc, min, sub, excl sql.NullString
		var dim, tag sql.NullString

		err := rows.Scan(
			&atomID, &version, &content, &tokenCount, &contentHash,
			&desc, &conc, &min,
			&category, &sub, &importance, &isMandatory, &excl, &createdAt,
			&dim, &tag,
		)
		if err != nil {
			logging.Get(logging.CategoryContext).Warn("Failed to scan atom row: %v", err)
			continue
		}

		atom, exists := atomMap[atomID]
		if !exists {
			atom = &PromptAtom{
				ID:             atomID,
				Version:        version,
				Content:        content,
				TokenCount:     tokenCount,
				ContentHash:    contentHash,
				Description:    desc.String,
				ContentConcise: conc.String,
				ContentMin:     min.String,
				Category:       AtomCategory(category),
				Subcategory:    sub.String,
				Importance:     importanceFromColumn(importance),
				IsMandatory:    isMandatory,
				IsExclusive:    excl.String,
				CreatedAt:      createdAt,
			}
			atoms = append(atoms, atom)
			atomMap[atomID] = atom
		}

		// Apply tag if present
		if dim.Valid && tag.Valid {
			c.appendTag(atom, dim.String, tag.String)
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating atoms: %w", err)
	}

	return atoms, nil
}

// appendTag helper to hydrate atom slices based on dimension
func (c *JITPromptCompiler) appendTag(atom *PromptAtom, dim, tag string) {
	switch dim {
	case "mode":
		atom.OperationalModes = append(atom.OperationalModes, tag)
	case "phase":
		atom.CampaignPhases = append(atom.CampaignPhases, tag)
	case "layer":
		atom.BuildLayers = append(atom.BuildLayers, tag)
	case "init_phase":
		atom.InitPhases = append(atom.InitPhases, tag)
	case "northstar_phase":
		atom.NorthstarPhases = append(atom.NorthstarPhases, tag)
	case "ouroboros_stage":
		atom.OuroborosStages = append(atom.OuroborosStages, tag)
	case "intent":
		atom.IntentVerbs = append(atom.IntentVerbs, tag)
	case "shard":
		atom.ShardTypes = append(atom.ShardTypes, tag)
	case "lang":
		atom.Languages = append(atom.Languages, tag)
	case "framework":
		atom.Frameworks = append(atom.Frameworks, tag)
	case "model":
		atom.Models = append(atom.Models, tag)
	case "provider":
		atom.Providers = append(atom.Providers, tag)
	case "state":
		atom.WorldStates = append(atom.WorldStates, tag)
	case "depends_on":
		atom.DependsOn = append(atom.DependsOn, tag)
	case "conflicts_with":
		atom.ConflictsWith = append(atom.ConflictsWith, tag)
	case "requires_tool":
		atom.RequiresTools = append(atom.RequiresTools, tag)
	case "section_of":
		head, order, _ := strings.Cut(tag, "#")
		atom.SectionOf = head
		atom.SectionOrder, _ = strconv.Atoi(order)
		if !slices.Contains(atom.DependsOn, head) {
			atom.DependsOn = append(atom.DependsOn, head)
		}
	}
}

// RegisterDB registers a named database with the JIT compiler.
// Known names:
//   - "corpus": Sets the project-level corpus database (embedded atoms synced to SQLite)
//   - "project": Alias for "corpus"
//
// dbPath is a filesystem path. The caller is responsible for ensuring the
// file exists. Call Close() to release all DB connections.
func (c *JITPromptCompiler) RegisterDB(name, dbPath string) error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if c.closed {
		return fmt.Errorf("prompt compiler is closed")
	}
	dsn, err := sqlitepath.LiveURI(dbPath, "", true)
	if err != nil {
		return fmt.Errorf("failed to open database %s: %w", dbPath, err)
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return fmt.Errorf("failed to open database %s: %w", dbPath, err)
	}
	sqlpragmas.ApplyDefaultPragmas(db, sqlpragmas.ProfileHot)

	// Verify connection is valid
	if pingErr := db.Ping(); pingErr != nil {
		db.Close()
		return fmt.Errorf("failed to ping database %s: %w", dbPath, pingErr)
	}

	c.dbMu.Lock()
	defer c.dbMu.Unlock()

	switch name {
	case "corpus", "project":
		// Close existing project DB if any
		if c.projectDB != nil {
			c.catalog.forgetHandle(c.projectDB)
			c.projectDB.Close()
		}
		c.projectDB = db
		logging.Get(logging.CategoryContext).Info("Registered corpus database: %s", dbPath)
	default:
		// Treat unknown names as shard IDs for flexibility
		c.shardMu.Lock()
		c.installShardDBLocked(shardDBKey(name), db)
		c.shardMu.Unlock()
		logging.Get(logging.CategoryContext).Info("Registered database %s: %s", name, dbPath)
	}

	c.bumpSourceEpoch()
	c.clearPromptCache("database registration updated")
	return nil
}

// shardDBKey normalizes a shard/agent identifier for the shardDBs map.
//
// Registration and lookup disagreed on case. A user agent is registered under
// its on-disk directory name (internal/system/factory.go: RegisterAgentDBWithJIT
// with agent.ID from DiscoverAgentsOnDisk, e.g. "RustExpert"), but every verb
// that reaches the compiler has been lower-cased on the way in — `nerd spawn
// RustExpert` becomes "/rustexpert" in the task executor's intentFor
// (internal/session/task_executor.go). A case-sensitive map turned that into a
// silent miss: the agent's own prompt atoms were loaded, indexed, and never
// selected. Normalizing both ends removes the whole class.
func shardDBKey(shardID string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(shardID), "/")))
}

// RegisterShardDB registers a shard-specific atom database.
// The DB should be the agent's unified knowledge database (.nerd/shards/{name}_knowledge.db)
// which contains both knowledge_atoms and prompt_atoms tables.
func (c *JITPromptCompiler) RegisterShardDB(shardID string, db *sql.DB) error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if c.closed {
		if db != nil {
			_ = db.Close()
		}
		return fmt.Errorf("prompt compiler is closed")
	}
	c.shardMu.Lock()
	c.installShardDBLocked(shardDBKey(shardID), db)
	c.shardMu.Unlock()
	c.bumpSourceEpoch()
	c.clearPromptCache(fmt.Sprintf("shard database registered: %s", shardID))
	return nil
}

// UnregisterShardDB is an explicit owner removal. Existing readers and scoped
// borrowers keep their handle until release, but new compiles no longer see it.
func (c *JITPromptCompiler) UnregisterShardDB(shardID string) {
	c.shardMu.Lock()
	registration, ok := c.shardDBs[shardDBKey(shardID)]
	if ok {
		delete(c.shardDBs, shardDBKey(shardID))
		registration.owned = false
		c.retireShardHandleLocked(registration)
		c.bumpSourceEpoch()
		c.clearPromptCache(fmt.Sprintf("shard database unregistered: %s", shardID))
	}
	c.shardMu.Unlock()
}

// LookupShardDB observes the current registration without acquiring ownership.
// Callers must not close the returned handle. Compiler reads pin their sources.
func (c *JITPromptCompiler) LookupShardDB(shardID string) (*sql.DB, bool) {
	c.shardMu.RLock()
	defer c.shardMu.RUnlock()
	registration, ok := c.shardDBs[shardDBKey(shardID)]
	if !ok {
		return nil, false
	}
	return registration.db, true
}

// LoadAtoms loads atoms from a database into memory.
// This is useful for pre-loading atoms for faster compilation.
func (c *JITPromptCompiler) LoadAtoms(ctx context.Context, db *sql.DB) ([]*PromptAtom, error) {
	return c.loadAtomsFromDB(ctx, db)
}

// GetConfig returns the current compiler configuration.
func (c *JITPromptCompiler) GetConfig() CompilerConfig {
	c.configMu.RLock()
	defer c.configMu.RUnlock()
	return c.config
}

func (c *JITPromptCompiler) configSnapshot() (CompilerConfig, uint64, selectorVectorConfig) {
	c.configMu.RLock()
	defer c.configMu.RUnlock()
	return c.config, c.configRevision, c.selector.vectorConfigSnapshot()
}

// SetConfig updates the compiler configuration.
func (c *JITPromptCompiler) SetConfig(config CompilerConfig) {
	c.configMu.Lock()
	defer c.configMu.Unlock()
	c.config = config
	c.configRevision++
	c.selector.SetVectorSearchTimeout(config.VectorSearchTimeout)
	// The sibling knob, and it was wired nowhere. SetVectorWeight had no
	// production caller and CompilerConfig.VectorSearchWeight had no
	// reader: two halves of one missing wire, which is why the selector
	// and the config each carried their own 0.3 with the same
	// "70% logic, 30% vector" comment attached.
	//
	// The zero is guarded because the two setters do NOT agree about what
	// one means. SetVectorSearchTimeout reads zero as "unset" and
	// keeps its current bound; SetVectorWeight clamps to [0,1] and takes a
	// zero literally, as pure logic. So wiring this unguarded would make a
	// partially-filled CompilerConfig silently turn vector scoring off --
	// the exact silent-failure shape this is being fixed to remove. Pure
	// logic is expressed by installing no vector searcher at all
	// (selector.go skips the search when vectorSearcher is nil).
	if config.VectorSearchWeight > 0 {
		c.selector.SetVectorWeight(config.VectorSearchWeight)
	}
	c.clearPromptCache("compiler configuration updated")
}

// SetLocalDB sets the LocalStore for semantic knowledge atom queries.
// This enables the Semantic Knowledge Bridge, allowing JIT to query
// knowledge atoms with embeddings for context-aware prompt assembly.
func (c *JITPromptCompiler) SetLocalDB(db *store.LocalStore) {
	c.dbMu.Lock()
	c.localDB = db
	c.dbMu.Unlock()
	c.bumpSourceEpoch()
}

// SetLearningStore sets the LearningStore for recalling learned intents.
func (c *JITPromptCompiler) SetLearningStore(ls *store.LearningStore) {
	c.dbMu.Lock()
	c.learningStore = ls
	c.dbMu.Unlock()
	c.bumpSourceEpoch()
}

// collectKnowledgeAtomsFrom searches the knowledge handles captured in src.
// A lookup that errors or times out (as opposed to finding nothing) marks
// the compile degraded.
func (c *JITPromptCompiler) collectKnowledgeAtomsFrom(ctx context.Context, cc *CompilationContext, config CompilerConfig, src compileSources, degraded *degradation, lookups *knowledgeLookups) []*PromptAtom {
	if cc == nil {
		return nil
	}
	db := src.localDB

	timeout := config.KnowledgeSearchTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	shardDB := src.shardDB
	hasShard := shardDB != nil
	if db == nil && !hasShard && len(src.experts) == 0 {
		return nil
	}

	query := buildExpandedQuery(cc)
	if query == "" {
		return nil
	}

	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Explicit task terms precede expanded routing terms in bounded lexical
	// retrieval (buildLexicalQuery), for experts and for the project's
	// lexical fallback alike. Search the selected expert first so a slow
	// project embedding cannot consume its entire deadline before the
	// expert is consulted.
	lexicalQuery := buildLexicalQuery(cc)
	expertAtoms := collectExpertKnowledgeAtoms(searchCtx, cc, shardDB, hasShard, lexicalQuery, degraded, lookups)
	pushed := collectPushedExpertKnowledge(searchCtx, src.experts, lexicalQuery, degraded, lookups)
	projectAtoms := c.collectProjectKnowledgeAtoms(searchCtx, db, query, lexicalQuery, degraded)
	if len(projectAtoms) == 0 && len(expertAtoms) == 0 && len(pushed) == 0 {
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}

	seen := make(map[string]struct{}, len(projectAtoms)+len(expertAtoms))
	result := make([]*PromptAtom, 0, len(projectAtoms)+len(expertAtoms))
	result = appendKnowledgePromptAtoms(result, seen, projectAtoms, cc.ShardID, "project", "")
	result = appendKnowledgePromptAtoms(result, seen, expertAtoms, cc.ShardID, "expert:"+shardDBKey(cc.ShardID), shardDBKey(cc.ShardID))
	pushedCount := 0
	for _, expert := range src.experts {
		// A pushed expert's rows carry no shard tag: they serve this
		// compile's own speaker, whose /shard regime would block a row
		// tagged with another agent's name.
		before := len(result)
		result = appendKnowledgePromptAtoms(result, seen, pushed[expert.key], "", expertSourceName(expert.key), expert.key)
		pushedCount += len(result) - before
	}
	if len(result) == 0 {
		return nil
	}

	logging.Get(logging.CategoryJIT).Debug(
		"Collected %d knowledge atoms (project=%d expert=%d pushed=%d) for query: %s",
		len(result), len(projectAtoms), len(expertAtoms), pushedCount, truncateQuery(query, 50))

	return result
}

// collectProjectKnowledgeAtoms searches existing project knowledge.
// Semantic search over query runs first; when it yields nothing (for example
// no embedding engine) a bounded lexical search over lexicalQuery, the task's
// own terms first, covers the same table.
func (c *JITPromptCompiler) collectProjectKnowledgeAtoms(ctx context.Context, db *store.LocalStore, query, lexicalQuery string, degraded *degradation) []store.KnowledgeAtom {
	if db == nil {
		return nil
	}
	if ctx.Err() != nil {
		degraded.add("knowledge")
		return nil
	}
	atoms, err := db.SearchKnowledgeAtomsSemantic(ctx, query, knowledgeRowsPerSource)
	if err != nil {
		// No embedding engine answers (nil, nil); an error is a real failure
		// of the healthy path, even when the lexical fallback below succeeds.
		degraded.add("knowledge")
	}
	if err == nil && len(atoms) > 0 {
		return atoms
	}
	if ctx.Err() != nil {
		degraded.add("knowledge")
		return nil
	}
	lex, lerr := db.SearchKnowledgeAtomsLexical(ctx, lexicalQuery, knowledgeRowsPerSource)
	if lerr != nil || len(lex) == 0 {
		if lerr != nil {
			degraded.add("knowledge")
			logging.Get(logging.CategoryJIT).Debug("Project knowledge lookup failed: %v", lerr)
		}
		return nil
	}
	return lex
}

// collectExpertKnowledgeAtoms searches only the selected expert's registered
// DB via its shared handle. It never iterates sibling experts, never opens a
// new store, and never closes a DB owned by the shard registry.
func collectExpertKnowledgeAtoms(ctx context.Context, cc *CompilationContext, shardDB *sql.DB, hasShard bool, query string, degraded *degradation, lookups *knowledgeLookups) []store.KnowledgeAtom {
	if !hasShard || shardDB == nil || cc == nil {
		return nil
	}
	key := shardDBKey(cc.ShardID)
	if err := ctx.Err(); err != nil {
		degraded.add("expert-knowledge")
		lookups.record(key, 0, err)
		return nil
	}
	atoms, err := store.SearchKnowledgeAtomsLexicalDB(ctx, shardDB, query, knowledgeRowsPerSource)
	lookups.record(key, len(atoms), err)
	if err != nil || len(atoms) == 0 {
		if err != nil {
			degraded.add("expert-knowledge")
			logging.Get(logging.CategoryJIT).Debug("Expert knowledge lookup failed for %s: %v", cc.ShardID, err)
		}
		return nil
	}
	return atoms
}

// knowledgeAtomToPromptAtom retains source identity and stored confidence in
// the actual context, so a tentative advisory is not rendered as an unqualified
// fact. Confidence describes the stored claim, not behavioral verification.
// It is rendered to two decimals: a retrieval score carries sixteen
// significant digits that differ on every lookup (measured 2026-09-22:
// confidence=0.751871803998947), which changed the prompt bytes -- and so the
// cacheable prefix -- for a distinction no reader acts on.
func knowledgeAtomToPromptAtom(atom store.KnowledgeAtom, shardID, source string) *PromptAtom {
	content := fmt.Sprintf("[knowledge source=%q concept=%q confidence=%.2f]\n%s", source, atom.Concept, atom.Confidence, atom.Content)
	atomID := "knowledge/" + HashContent(content)[:8]
	pa := NewPromptAtom(atomID, CategoryKnowledge, content)
	pa.RetrievedContext = true
	pa.IsMandatory = false
	if shardID != "" {
		pa.ShardTypes = []string{shardDBKey(shardID)}
	}
	return pa
}

// knowledgeRowsPerSource bounds one knowledge source's rows in a compile. Each
// source is searched with this limit, so the bound holds by retrieval, and the
// compile's knowledge grows with the sources the kernel put in it (the
// project, the speaking expert, each pushed expert), not past them. It
// replaced a cap of ten on the merged set, which dropped a third source's
// rows unseen once the first two had filled it.
const knowledgeRowsPerSource = 5

// appendKnowledgePromptAtoms converts one source's hits and dedupes them
// against everything already appended: by ephemeral atom ID, and by body. The
// ID hashes the rendered row, source and concept included, so the same text
// held under two concepts or by two sources entered the prompt once per copy:
// live 2026-11-12 a step prompt carried one 851-char paragraph three times
// (one agent file indexed from three mirror paths) and one 4.9k-char page
// twice (two experts' knowledge bases). The first copy, from the source
// searched first, is kept.
//
// A row from the same source page as one already appended (knowledgePageKey)
// whose text overlaps it (knowledgeTextOverlaps) is the same knowledge twice
// -- one page indexed in two KBs, or re-split -- and also counts once.
func appendKnowledgePromptAtoms(dst []*PromptAtom, seen map[string]struct{}, atoms []store.KnowledgeAtom, shardID, source, expertKey string) []*PromptAtom {
	for _, atom := range atoms {
		pa := knowledgeAtomToPromptAtom(atom, shardID, source)
		if expertKey != "" {
			pa.KnowledgeExpert, pa.KnowledgeConcept = expertKey, atom.Concept
		}
		body := "body:" + HashContent(strings.TrimSpace(atom.Content))
		if _, dup := seen[pa.ID]; dup {
			continue
		}
		if _, dup := seen[body]; dup {
			continue
		}
		if overlapsAppendedPage(dst, atom) {
			continue
		}
		seen[pa.ID] = struct{}{}
		seen[body] = struct{}{}
		dst = append(dst, pa)
	}
	return dst
}

// overlapsAppendedPage reports whether a retrieved row repeats a row already
// appended from the same source page.
func overlapsAppendedPage(dst []*PromptAtom, atom store.KnowledgeAtom) bool {
	page := knowledgePageKey(atom.Concept)
	if page == "" {
		return false
	}
	for _, kept := range dst {
		if kept == nil || !kept.RetrievedContext {
			continue
		}
		concept, body := retrievedConceptAndBody(kept)
		if knowledgePageKey(concept) == page && knowledgeTextOverlaps(body, atom.Content) {
			return true
		}
	}
	return false
}

// retrievedConceptAndBody recovers a rendered knowledge row's concept and
// stored text from its header line.
func retrievedConceptAndBody(pa *PromptAtom) (concept, body string) {
	header, body, _ := strings.Cut(pa.Content, "\n")
	if pa.KnowledgeConcept != "" {
		return pa.KnowledgeConcept, body
	}
	if _, rest, ok := strings.Cut(header, ` concept="`); ok {
		if c, _, ok := strings.Cut(rest, `" confidence=`); ok {
			concept = c
		}
	}
	return concept, body
}

// knowledgePageKey is the page a knowledge concept was cut from: the concept
// without a trailing section or paragraph index ("web/go/section_36" ->
// "web/go"; an ecosystem paragraph -> its path). "" when the concept names no
// page.
func knowledgePageKey(concept string) string {
	concept = strings.TrimSpace(concept)
	if concept == "" {
		return ""
	}
	if _, rest, ok := strings.Cut(concept, " path="); ok {
		path, _, _ := strings.Cut(rest, " ")
		return "path:" + path
	}
	if i := strings.LastIndexAny(concept, "/:"); i > 0 {
		tail := concept[i+1:]
		if strings.HasPrefix(tail, "section_") || strings.HasPrefix(tail, "part_") {
			return concept[:i]
		}
	}
	return concept
}

// knowledgeTextOverlaps reports whether two rows of one page say the same
// thing: one contains the other (whitespace folded), or most of the shorter
// one's lines occur in the longer one.
func knowledgeTextOverlaps(a, b string) bool {
	fa, fb := strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " ")
	if fa == "" || fb == "" {
		return false
	}
	if strings.Contains(fa, fb) || strings.Contains(fb, fa) {
		return true
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	lines := map[string]bool{}
	for _, line := range strings.Split(long, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines[t] = true
		}
	}
	total, shared := 0, 0
	for _, line := range strings.Split(short, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		total++
		if lines[t] {
			shared++
		}
	}
	const overlapPercent = 80
	return total > 0 && shared*100 >= total*overlapPercent
}

// collectLearningAtomsFrom recalls from the learning store captured in src.
// Recall errors (not empty recalls) mark the compile degraded.
func (c *JITPromptCompiler) collectLearningAtomsFrom(ctx context.Context, cc *CompilationContext, config CompilerConfig, src compileSources, degraded *degradation) []*PromptAtom {
	ls := src.learning

	timeout := config.VectorSearchTimeout
	if timeout <= 0 {
		timeout = defaultVectorSearchTimeout
	}

	if ls == nil || cc == nil {
		return nil
	}

	query := buildExpandedQuery(cc)
	if query == "" {
		return nil
	}

	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Search the explicit target before expanded routing terms. Always include
	// lexical retrieval: an older vector hit must not hide an unembedded fact.
	lexicalQuery := strings.TrimSpace(cc.IntentTarget + " " + cc.SemanticQuery + " " + query)
	lexical, lexErr := ls.RecallLearningsLexicalContext(searchCtx, lexicalQuery, 5)
	if lexErr != nil {
		degraded.add("learning")
		logging.Get(logging.CategoryJIT).Debug("Lexical learning atom search failed: %v", lexErr)
	}
	var semantic []store.LearningRecallHit
	if src.vectorSearcher != nil {
		if queryEmbedding, err := src.vectorSearcher.EmbedQuery(searchCtx, query); err == nil {
			semantic, err = ls.RecallLearningsByEmbeddingContext(searchCtx, queryEmbedding, 5)
			if err != nil {
				degraded.add("learning")
				logging.Get(logging.CategoryJIT).Debug("Semantic learning atom search failed, falling back to lexical: %v", err)
			}
		} else {
			degraded.add("learning")
			logging.Get(logging.CategoryJIT).Debug("Failed to embed query for learning atom search: %v", err)
		}
	}

	hits := mergeLearningRecallHits(lexical, semantic, 5)

	if len(hits) == 0 {
		return nil
	}

	result := make([]*PromptAtom, 0, len(hits))
	for _, hit := range hits {
		body, err := ls.RecallLearningContentContext(searchCtx, hit)
		if err != nil {
			degraded.add("learning")
			logging.Get(logging.CategoryJIT).Debug("Learning content unavailable: %v", err)
			continue
		}
		// Confidence to two decimals, as knowledgeAtomToPromptAtom renders it.
		content := fmt.Sprintf("[learning shard=%q source_campaign=%q learned_at=%q confidence=%.2f]\n%s: %s",
			hit.ShardType, hit.SourceCampaign, hit.LearnedAt.Format(time.RFC3339), hit.Confidence, hit.Predicate, body)
		atomID := "learning/" + HashContent(content)[:8]
		pa := NewPromptAtom(atomID, CategoryKnowledge, content)
		pa.RetrievedContext = true
		pa.IsMandatory = false
		if cc.ShardID != "" {
			pa.ShardTypes = []string{shardDBKey(cc.ShardID)}
		}
		result = append(result, pa)
	}

	logging.Get(logging.CategoryJIT).Debug(
		"Collected %d learning atoms for query: %s",
		len(result), truncateQuery(query, 50))

	return result
}

// Interleave ranked sources without comparing incomparable vector and lexical
// scores. Identity includes the shard because learning IDs are database-local.
func mergeLearningRecallHits(lexical, semantic []store.LearningRecallHit, limit int) []store.LearningRecallHit {
	type key struct {
		shard string
		id    int64
	}
	seen := make(map[key]bool)
	var result []store.LearningRecallHit
	for i := 0; i < max(len(lexical), len(semantic)) && len(result) < limit; i++ {
		for _, source := range [][]store.LearningRecallHit{lexical, semantic} {
			if i >= len(source) || len(result) >= limit {
				continue
			}
			hit := source[i]
			k := key{hit.ShardType, hit.LearningID}
			if !seen[k] {
				seen[k] = true
				result = append(result, hit)
			}
		}
	}
	return result
}

// truncateQuery truncates a query string for logging.
func truncateQuery(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if runes := []rune(s); len(runes) > maxLen {
		return string(runes[:maxLen]) + "..."
	}
	return s
}

// StartPromptVectorBackfill embeds, in the background, every project corpus
// atom that has no vector from engine's model, in bounded batches until none
// is left: a fresh workspace's corpus ships without vectors (no model is known
// when it is built), and vector atom retrieval skipped every atom until a
// manual `nerd embedding reembed`. The work is the compiler's: it runs under
// the compiler's stop context and Close joins it before the project database
// closes. It reports whether the backfill started.
func (c *JITPromptCompiler) StartPromptVectorBackfill(engine embedding.EmbeddingEngine) bool {
	if engine == nil {
		return false
	}
	c.lifecycleMu.Lock()
	if c.closed {
		c.lifecycleMu.Unlock()
		return false
	}
	c.dbMu.RLock()
	db := c.projectDB
	c.dbMu.RUnlock()
	if db == nil {
		c.lifecycleMu.Unlock()
		return false
	}
	c.wg.Add(1)
	c.lifecycleMu.Unlock()
	go func() {
		defer c.wg.Done()
		total := 0
		for {
			n, err := BackfillMissingPromptVectors(c.stopContext, db, "project corpus", engine, BackfillPromptLimit)
			total += n
			if err != nil {
				if c.stopContext.Err() == nil {
					logging.Get(logging.CategoryStore).Warn("Prompt vector backfill stopped after %d atom(s): %v", total, err)
				}
				return
			}
			if n == 0 {
				if total > 0 {
					logging.Get(logging.CategoryStore).Info("Prompt vector backfill: %d atom(s) embedded with %s", total, engine.Name())
				}
				return
			}
		}
	}()
	return true
}
