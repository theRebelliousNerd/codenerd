// Package types provides shared type definitions used across codeNERD packages.
// This package exists to break import cycles between core, articulation, and autopoiesis.
// Types in this package should be foundational data structures with no complex dependencies.
package types

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// =============================================================================
// CONTEXT KEYS & HELPERS
// =============================================================================

// sessionContextKey is the context key for passing SessionContext.
type sessionContextKeyType struct{}

var sessionContextKey = sessionContextKeyType{}

// WithSessionContext returns a context with the SessionContext attached.
// This enables passing session context through execution loops (thread-safe).
func WithSessionContext(ctx context.Context, sessionCtx *SessionContext) context.Context {
	return context.WithValue(ctx, sessionContextKey, sessionCtx)
}

// GetSessionContext retrieves the SessionContext from the context if it exists.
func GetSessionContext(ctx context.Context) *SessionContext {
	if sCtx, ok := ctx.Value(sessionContextKey).(*SessionContext); ok {
		return sCtx
	}
	return nil
}

// =============================================================================
// MANGLE FACT TYPES
// =============================================================================

// MangleAtom represents a Mangle name constant (starting with /).
// This explicit type avoids ambiguity between strings and atoms.
type MangleAtom string

// MangleString represents an explicit Mangle string constant.
// It always produces a string constant, never a name, whatever the value looks like.
// It is the explicit counterpart to MangleAtom.
type MangleString string

// Fact represents a single logical fact (atom) in the EDB.
type Fact struct {
	Predicate string
	Args      []any
}

// IsFactPredicateName reports whether s is a non-reserved predicate in the
// Fact API's bare identifier subset: an ASCII lowercase first letter followed
// by ASCII letters, digits or underscores. Source Mangle also allows qualified
// spellings, which this API has never admitted.
func IsFactPredicateName(s string) bool {
	if len(s) == 0 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	// These lowercase tokens are reserved in the pinned Mangle grammar.
	switch s {
	case "bound", "descr", "do", "inclusion", "let", "now", "opt", "temporal":
		return false
	}
	for i := 1; i < len(s); i++ {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_') {
			return false
		}
	}
	return true
}

func isValidMangleNameConstant(v string) bool {
	if !strings.HasPrefix(v, "/") {
		return false
	}

	// Whitespace is never valid in Mangle name constants
	if strings.ContainsAny(v, " \t\n\r") {
		return false
	}

	// File paths should NOT be treated as name constants.
	// Mangle atoms are typically short like /true, /markdown, /coder
	// while file paths look like /mnt/c/path/to/file.go

	// Just "/" with nothing after is invalid
	if v == "/" {
		return false
	}

	// Double slash is never valid in Mangle names
	if strings.Contains(v, "//") {
		return false
	}

	// Mangle supports hierarchical names like /a/b but deep paths
	// like /a/b/c/d are likely file paths, not atoms.
	if strings.Count(v, "/") > 2 {
		return false
	}

	// Common file extensions indicate a file path
	if hasFileExtension(v) {
		return false
	}

	_, err := ast.Name(v)
	return err == nil
}

// MangleConstantFromString applies the plain Go string convention used by Fact.
func MangleConstantFromString(value string) ast.Constant {
	if isValidMangleNameConstant(value) {
		name, _ := ast.Name(value)
		return name
	}
	return ast.String(value)
}

// hasFileExtension checks if the string ends with a common file extension.
func hasFileExtension(v string) bool {
	commonExts := []string{
		".go", ".md", ".py", ".js", ".ts", ".tsx", ".jsx",
		".yaml", ".yml", ".json", ".txt", ".mg", ".html", ".css",
		".sh", ".bash", ".ps1", ".bat", ".exe", ".dll", ".so",
		".c", ".h", ".cpp", ".hpp", ".rs", ".rb", ".java",
		".xml", ".toml", ".ini", ".cfg", ".conf", ".log",
	}
	lowerV := strings.ToLower(v)
	for _, ext := range commonExts {
		if strings.HasSuffix(lowerV, ext) {
			return true
		}
	}
	return false
}

// MangleSource renders a fact for reload by the Mangle evaluator. Native
// temporal arguments use the engine's built-in constructors. It returns the
// empty string when an argument cannot be rendered. Writers use MarshalMangle
// to report the error before publishing a file.
func (f Fact) MangleSource() string {
	source, _ := f.MarshalMangle()
	return source
}

// String renders a fact for display, including the original spelling of
// times outside the evaluator's native nanosecond range.
func (f Fact) String() string {
	buf := make([]byte, 0, len(f.Predicate)+2+24*len(f.Args))
	buf = append(buf, f.Predicate...)
	buf = append(buf, '(')
	for i, arg := range f.Args {
		if i > 0 {
			buf = append(buf, ", "...)
		}
		switch v := arg.(type) {
		case MangleAtom:
			buf = append(buf, v...)
		case MangleString:
			buf = strconv.AppendQuote(buf, string(v))
		case string:
			// Handle valid Mangle name constants (start with /).
			// NOTE: Many normal strings can start with "/" (e.g., Go comments "//", Unix paths),
			// so we only treat it as a name constant if it parses as one.
			if isValidMangleNameConstant(v) {
				buf = append(buf, v...)
			} else {
				buf = strconv.AppendQuote(buf, v)
			}
		case int:
			buf = strconv.AppendInt(buf, int64(v), 10)
		case int64:
			buf = strconv.AppendInt(buf, v, 10)
		case float64:
			buf = appendMangleFloat(buf, v)
		case float32:
			// ToAtom widens float32, so preserve the entire widened value.
			buf = appendMangleFloat(buf, float64(v))
		case time.Time:
			buf = strconv.AppendQuote(buf, v.Format(time.RFC3339Nano))
		case time.Duration:
			buf = strconv.AppendQuote(buf, v.String())
		case bool:
			if v {
				buf = append(buf, "/true"...)
			} else {
				buf = append(buf, "/false"...)
			}
		case map[string]any, []any, []string, []int, []int64, []float64:
			// Containers must render the way ToAtom encodes them: as a quoted
			// JSON string. The previous %v fallback emitted a bare `map[a:b]`,
			// which is not merely lossy — it is not lexically valid Mangle, and
			// this output is not display-only. northstar.RenderVisionMangle
			// writes Fact.String() into a .mg file that the kernel loads at
			// boot, so one container-valued fact would have made the whole
			// generated file fail to parse.
			buf = append(buf, quoteJSON(v)...)
		default:
			// Same reasoning as the container branch: whatever this is, it has
			// to leave here as a single valid Mangle token. ToAtom rejects
			// unknown types outright, but String cannot return an error, so it
			// quotes instead of emitting a bare pointer address.
			buf = append(buf, quoteJSONOrValue(v)...)
		}
	}
	buf = append(buf, ")."...)
	return string(buf)
}

// appendMangleFloat retains the existing six decimal places where that is
// enough to recover the value. The decimal point keeps whole floats distinct
// from integers. Finite fractions need shortest round-trip fixed-point text
// because the Mangle float grammar requires a point even with an exponent.
func appendMangleFloat(buf []byte, v float64) []byte {
	if math.Trunc(v) == v || math.IsNaN(v) {
		return strconv.AppendFloat(buf, v, 'f', 6, 64)
	}
	start := len(buf)
	buf = AppendMangleFloatLiteral(buf, v)
	decimal := bytes.IndexByte(buf[start:], '.')
	places := len(buf) - start - decimal - 1
	return append(buf, "000000"[:max(6-places, 0)]...)
}

// AppendMangleFloatLiteral appends the shortest fixed-point spelling of a
// finite Float64 value that round-trips to the same bits. The decimal point
// keeps whole-valued floats and negative zero distinct from integer tokens.
func AppendMangleFloatLiteral(buf []byte, value float64) []byte {
	start := len(buf)
	buf = strconv.AppendFloat(buf, value, 'f', -1, 64)
	if bytes.IndexByte(buf[start:], '.') < 0 {
		buf = append(buf, '.', '0')
	}
	return buf
}

// quoteJSON renders a container as a quoted JSON string constant, matching what
// ToAtom stores. A nil container encodes as "null", exactly as ToAtom does, so
// the two renderings cannot disagree about an empty-vs-absent value.
func quoteJSON(v any) string {
	b, err := MarshalFactJSON(v)
	if err != nil {
		return fmt.Sprintf("%q", fmt.Sprintf("%v", v))
	}
	return fmt.Sprintf("%q", string(b))
}

// quoteJSONOrValue renders an argument of unknown type as a quoted Mangle string
// constant, preferring its JSON encoding. Values that JSON-encode to nothing
// useful (pointers to unexported-only structs, funcs, channels) fall back to
// their %v form — still quoted, because the one thing that must not happen is a
// bare token that makes the whole fact unparseable.
func quoteJSONOrValue(v any) string {
	if b, err := MarshalFactJSON(v); err == nil && len(b) > 0 && string(b) != "null" && string(b) != "{}" {
		return fmt.Sprintf("%q", string(b))
	}
	return fmt.Sprintf("%q", fmt.Sprintf("%v", v))
}

// ToAtom converts a Fact to a Mangle AST Atom for direct store insertion.
func (f Fact) ToAtom() (ast.Atom, error) {
	// Fail closed on malformed predicate names: an atom whose predicate no
	// rule or query can name would poison the EDB silently. Mirrors the
	// grammar validator (internal/mangle/grammar.go); types cannot import
	// mangle (import cycle), so the check lives here at the conversion choke.
	if !IsFactPredicateName(f.Predicate) {
		return ast.Atom{}, fmt.Errorf("Fact: invalid predicate name %q \u2014 want a non-reserved ASCII identifier beginning with a lowercase letter", f.Predicate)
	}
	var terms []ast.BaseTerm
	if len(f.Args) > 0 {
		terms = make([]ast.BaseTerm, 0, len(f.Args))
	}
	for _, arg := range f.Args {
		switch v := arg.(type) {
		case MangleAtom:
			s := string(v)
			// MangleAtom should always start with / for name constants.
			// If it doesn't, treat it as a string constant instead of failing.
			// This provides defense against malformed MangleAtom values.
			if !strings.HasPrefix(s, "/") {
				terms = append(terms, ast.String(s))
				continue
			}
			c, err := ast.Name(s)
			if err != nil {
				return ast.Atom{}, err
			}
			terms = append(terms, c)
		case MangleString:
			terms = append(terms, ast.String(string(v)))
		case string:
			terms = append(terms, MangleConstantFromString(v))
		case int:
			terms = append(terms, ast.Number(int64(v)))
		case int64:
			terms = append(terms, ast.Number(v))
		case float32:
			terms = append(terms, ast.Float64(float64(v)))
		case float64:
			terms = append(terms, ast.Float64(v))
		case time.Time:
			nanos := v.UnixNano()
			if !time.Unix(0, nanos).Equal(v) {
				return ast.Atom{}, fmt.Errorf("Fact(%s): time %s at index %d is outside the signed Unix nanosecond range", f.Predicate, v, len(terms))
			}
			terms = append(terms, ast.Time(nanos))
		case time.Duration:
			// Native DurationType: store as nanoseconds
			terms = append(terms, ast.Duration(int64(v)))
		case bool:
			if v {
				terms = append(terms, ast.TrueConstant)
			} else {
				terms = append(terms, ast.FalseConstant)
			}
		case map[string]any, []any, []string, []int, []int64, []float64:
			// Containers — serialize to JSON. Many call sites (pending_action,
			// virtual_store payloads, intent metadata) pass containers as
			// opaque /string-shaped blobs; rejecting them here would break
			// production assert paths. JSON keeps the content reproducible
			// for downstream consumers without leaking pointer-shaped data.
			b, err := MarshalFactJSON(v)
			if err != nil {
				return ast.Atom{}, fmt.Errorf(
					"Fact(%s): container arg at index %d failed JSON-encode: %w",
					f.Predicate, len(terms), err)
			}
			terms = append(terms, ast.String(string(b)))
		case nil:
			// Explicit nil: caller almost certainly intended a typed value;
			// reject loudly so the offending assert site is identified
			// instead of poisoning the kernel with the literal string
			// "<nil>" (which then breaks numeric rules at eval time).
			return ast.Atom{}, fmt.Errorf(
				"Fact(%s): nil arg at index %d — assert with a typed value",
				f.Predicate, len(terms))
		default:
			// Unknown argument type. The fallback used to silently coerce
			// via fmt.Sprintf("%v", v), which for struct pointers /
			// interfaces produces strings like "0x7ff63be770e0" — a Go
			// memory address. That value then propagates into the kernel
			// as a StringType constant and, when a numeric builtin
			// (fn:plus, fn:minus, fn:max, etc.) fires on it, evaluation
			// dies with "value 0x... (1) is not a number". The diff
			// engine then falls back to full eval and dies the same way.
			//
			// Best-effort: if the value JSON-encodes to something sensible
			// (a struct with public fields, a wrapped scalar), use that.
			// Pointers, channels, funcs, and unexported-only structs will
			// produce "null" or empty objects — bounce those with a
			// structured error naming the predicate and arg index so the
			// offending caller is identifiable at assert time.
			b, jerr := MarshalFactJSON(v)
			if jerr == nil && len(b) > 0 && string(b) != "null" && string(b) != "{}" {
				terms = append(terms, ast.String(string(b)))
				break
			}
			return ast.Atom{}, fmt.Errorf(
				"Fact(%s): unsupported arg type %T at index %d (value %v); "+
					"assert with string/int/int64/float64/bool/time/MangleAtom or a JSON-encodable container",
				f.Predicate, v, len(terms), v)
		}
	}

	return ast.NewAtom(f.Predicate, terms...), nil
}

// =============================================================================
// STRUCTURED INTENT - Parsed User Intent
// =============================================================================

// StructuredIntent represents the parsed user intent from the perception transducer.
type StructuredIntent struct {
	ID         string // Unique intent ID
	Category   string // /query, /mutation, /instruction
	Verb       string // /explain, /refactor, /debug, /generate
	Target     string // File, symbol, or concept target
	Constraint string // Additional constraints
}

// =============================================================================
// TOOL INFO - Registered Tool Metadata
// =============================================================================

// ToolInfo contains information about a registered tool.
// This is the canonical definition - both core and autopoiesis should use this.
type ToolInfo struct {
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	BinaryPath   string    `json:"binary_path"`
	Hash         string    `json:"hash"`
	RegisteredAt time.Time `json:"registered_at"`
	ExecuteCount int64     `json:"execute_count"`
}

// =============================================================================
// SHARD SUMMARY - Compressed Execution History
// =============================================================================

// ShardSummary represents a compressed summary of a prior shard execution.
type ShardSummary struct {
	ShardType string    // "reviewer", "coder", "tester", "researcher"
	Task      string    // Original task (truncated)
	Summary   string    // Compressed output summary
	Timestamp time.Time // When executed
	Success   bool      // Whether it succeeded
}

// =============================================================================
// KNOWLEDGE SUMMARY - LLM-First Knowledge Discovery
// =============================================================================

// KnowledgeSummary represents knowledge gathered from a specialist consultation.
// Used for handoff to action shards (coder, tester) when user wants to act on
// information gathered during knowledge discovery.
type KnowledgeSummary struct {
	Specialist string // The specialist/agent that provided this knowledge
	Topic      string // The query/topic that was researched
	Summary    string // Truncated summary for context budget management
	FullOutput string // Complete response (may be stored separately for retrieval)
}

// ToolExecutionSummary provides a summary of a tool execution for LLM context.
// This is a lightweight representation for SessionContext (full data in ToolStore SQLite).
type ToolExecutionSummary struct {
	CallID     string // Unique identifier for the execution
	ToolName   string // Name of the tool executed
	Action     string // The action that triggered the tool
	Success    bool   // Whether execution succeeded
	ResultSize int    // Size of the result in bytes
	DurationMs int64  // Execution duration in milliseconds
	Summary    string // Truncated result for context budget (first 500 chars)
}

// =============================================================================
// SESSION CONTEXT - Blackboard Pattern
// =============================================================================

// AmbientContext is the user's editor state, as an editor bridge reports it
// in .nerd/ambient.json (ReadAmbient). Perception shows it to the model as
// where the user is looking, so it is only ever what the bridge wrote, and
// only while the bridge keeps the file fresh.
//
// The file is one JSON object; every key is optional, and an unknown key is
// an error:
//
//	{
//	  "active_file":   "internal/core/kernel.go",
//	  "cursor_line":   120,
//	  "selected_text": "func (k *RealKernel) Query(...)",
//	  "diagnostics":   ["kernel.go:122:9: undefined: rows"]
//	}
//
// active_file is workspace-relative or absolute, cursor_line is 1-based (0
// means unknown), and diagnostics are the editor's own, one per string.
type AmbientContext struct {
	ActiveFile   string   `json:"active_file,omitempty"`
	CursorLine   int      `json:"cursor_line,omitempty"`
	SelectedText string   `json:"selected_text,omitempty"`
	Diagnostics  []string `json:"diagnostics,omitempty"`
}

// SessionContext holds compressed session context for shard injection (Blackboard Pattern).
// This enables shards to understand the full session history without token explosion.
// Extended to include all context types specified in the codeNERD architecture.
//
// Layout decision (OPEN-QUESTIONS Q4): the field groups below stay FLAT.
// Nesting them into sub-structs (Git, TDD, Campaign, …) was considered and
// rejected: every populate* function in cmd/nerd/chat/model_session_context.go
// and every prompt assembler reads these by direct field name, so nesting is a
// rename of ~40 fields across packages that buys navigability only — the
// section banners already give that. Revisit only when a section needs its own
// behaviour (methods, zero-value semantics, or independent serialization),
// which is the point at which a struct earns its existence.
type SessionContext struct {
	// ==========================================================================
	// CORE CONTEXT (Original)
	// ==========================================================================
	CompressedHistory string            // Semantically compressed session (from compressor)
	RecentFindings    []string          // Recent reviewer/tester findings
	RecentActions     []string          // Recent shard actions taken
	ActiveFiles       []string          // Files currently in focus
	ExtraContext      map[string]string // Additional context key-values
	Ambient           *AmbientContext   // Current ambient IDE context (cursor, selection, etc.)
	Brief             string            // The running brief, rendered (perception.Brief.Render); perception returns it updated
	RunningWork       string            // What the running work has done, as the harness measured it (chat side turns); perception answers questions about the work from it

	// ==========================================================================
	// DREAM MODE (Simulation/Learning)
	// ==========================================================================
	DreamMode bool // When true, shard should ONLY describe what it would do, not execute

	// ==========================================================================
	// WORLD MODEL / EDB FACTS
	// ==========================================================================
	ImpactedFiles      []string // Files transitively affected by current changes (impacted/1)
	CurrentDiagnostics []string // Active errors/warnings from diagnostic/5
	SymbolContext      []string // Relevant symbols in scope (symbol_graph)
	DependencyContext  []string // 1-hop dependencies for target file(s)

	// ==========================================================================
	// USER INTENT & FOCUS
	// ==========================================================================
	UserIntent       *StructuredIntent // Parsed intent from perception transducer
	FocusResolutions []string          // Resolved paths from fuzzy references

	// ==========================================================================
	// CAMPAIGN CONTEXT (Multi-Phase Goals)
	// ==========================================================================
	CampaignActive     bool     // Whether a campaign is in progress
	CampaignPhase      string   // Current phase name/ID
	CampaignGoal       string   // Current phase objective
	TaskDependencies   []string // What this task depends on (blocking tasks)
	LinkedRequirements []string // Requirements/specs this task fulfills

	// ==========================================================================
	// GIT STATE / CHESTERTON'S FENCE
	// ==========================================================================
	GitBranch        string   // Current branch name
	GitModifiedFiles []string // Uncommitted/modified files
	GitRecentCommits []string // Recent commit messages (for Chesterton's Fence)
	GitUnstagedCount int      // Number of unstaged changes

	// ==========================================================================
	// TEST STATE (TDD LOOP)
	// ==========================================================================
	TestState     string   // /passing, /failing, /pending, /unknown
	FailingTests  []string // Names/paths of failing tests
	TDDRetryCount int      // Current TDD repair loop iteration

	// ==========================================================================
	// CROSS-SHARD EXECUTION HISTORY
	// ==========================================================================
	PriorShardOutputs []ShardSummary // Recent shard executions with summaries

	// ==========================================================================
	// DOMAIN KNOWLEDGE (Type B Specialists)
	// ==========================================================================
	KnowledgeAtoms  []string // Relevant domain expertise facts
	SpecialistHints []string // Hints from specialist knowledge base

	// ==========================================================================
	// REFLECTION HITS (System 2 Memory)
	// ==========================================================================
	ReflectionHits []string // Summaries of recalled traces/learnings

	// ==========================================================================
	// GATHERED KNOWLEDGE (LLM-First Knowledge Discovery)
	// ==========================================================================
	// Knowledge gathered from specialists during the current session.
	// Populated by the TUI when LLM requests specialist consultation.
	GatheredKnowledge []KnowledgeSummary

	// ==========================================================================
	// AVAILABLE TOOLS (Autopoiesis/Ouroboros)
	// ==========================================================================
	AvailableTools []ToolInfo // Self-generated tools available for execution

	// ==========================================================================
	// RECENT TOOL EXECUTIONS (for LLM context awareness)
	// ==========================================================================
	RecentToolExecutions []ToolExecutionSummary // Recent tool results for context

	// ==========================================================================
	// CONSTITUTIONAL CONSTRAINTS
	// ==========================================================================
	AllowedActions []string // Permitted actions for this shard
	BlockedActions []string // Explicitly denied actions
	SafetyWarnings []string // Active safety concerns
}
