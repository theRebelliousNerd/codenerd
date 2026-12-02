# world — Implemented Spec (Flagship)

> Last verified against codebase: **2026-07-13**  
> Status: Living reference — code-grounded full corpus  
> Source of truth: `internal/world/` (+ `internal/world/lsp/`)  
> Schema companion: `internal/core/defaults/schemas_world.mg`  
> **Implementation: ~37 non-test Go files, ~31 test files, 1 subpackage (`lsp`), 0 package-local `.mg`**

---

## 1. Purpose

`internal/world` is codeNERD’s **workspace perception layer**: it turns the filesystem and source ASTs into **Mangle EDB facts** the kernel can reason over.

It is not the executive (that is Mangle/kernel policy). It is not the LLM. It is the **transducer** from disk reality → structured atoms:

```
disk tree + source text
        │
        ▼
 Scanner / Cartographer / CodeDOM / DataFlow / LSP
        │
        ▼
 core.Fact{Predicate, Args}  ──LoadFacts / ApplyIncremental──►  Kernel EDB
        │
        ▼
 policy queries (file_exists, code_defines, spreading activation, impact, …)
```

Two critical surfaces dominate this package and must be understood together:

1. **Filesystem topology** — portable `file_topology` / `directory` identity, hashing, ignore rules, incremental deltas.
2. **AST / holographic projection** — `symbol_graph`, `code_defines` / `code_calls`, data-flow guards, CodeDOM elements, holographic context for agents.

---

## 2. Source inventory (1:1)

### 2.1 Package tree

| Path | Role |
|------|------|
| `internal/world/` | Primary package (`package world`) |
| `internal/world/lsp/` | Mangle LSP → world-fact projection |
| `internal/world/testdata/` | Large-file fixtures |
| `internal/world/debug_program_ERROR.mg` | Crash dump artifact (not product source) |
| `Docs/architecture/world/` | This corpus |

### 2.2 Role map (non-test Go)

| Cluster | Files | Responsibility |
|---------|-------|----------------|
| **FS topology** | `fs.go`, `scanner_config.go`, `cache.go`, `incremental_scan.go`, `refresh.go`, `apply_incremental.go`, `persist.go`, `deep_scan.go`, `git_scanner.go` | Walk, hash, ignore, cache, delta apply, DB snapshot, git churn |
| **Fast AST (scan-path)** | `ast.go`, `ast_treesitter.go`, `mangle_fastparse.go` | Tree-sitter / cartographer symbols during scan → `symbol_graph` |
| **Deep holographic map** | `cartographer.go`, `dataflow*.go`, `dataflow_cache.go` | Go `go/ast` deep facts + multi-lang data flow |
| **CodeDOM** | `parser_interface.go`, `parser_factory.go`, `go_parser.go`, `python_parser.go`, `typescript_parser.go`, `rust_parser.go`, `mangle_parser.go`, `code_elements.go`, `code_elements_mangle.go` | Polyglot `CodeElement` + language Stratum-0 facts |
| **Scope (1-hop)** | `scope.go` | Open active file + package/import neighborhood → scope EDB |
| **Holographic agent context** | `holographic.go`, `holographic_cache.go`, `holographic_formatting.go`, `holographic_impact.go` | Package X-ray + impact-prioritized callers for LLM injection |
| **Predicates / types** | `world_predicates.go`, `types.go`, `graph_interface.go` | Replaceable predicate set; cycle-break aliases |
| **Test selection** | `test_dependency.go` | Test→source graph for codedom |
| **LSP** | `lsp/manager.go` | Index Mangle workspace; project defs/refs/diags |

### 2.3 Largest files (approximate line counts from prior inventory)

| Path | ~Lines | Hotspot |
|------|-------:|---------|
| `scope.go` | 1023 | 1-hop scope, encoding diagnostics, fact emission |
| `rust_parser.go` | 784 | Tree-sitter CodeDOM for Rust |
| `holographic_impact.go` | 750 | Impact priority + caller body extraction |
| `ast_treesitter.go` | 736 | Fast multi-lang symbol_graph |
| `dataflow.go` | 706 | Go scope-range data-flow facts |
| `typescript_parser.go` | 643 | TS/JS CodeDOM |
| `holographic.go` | 614 | Package-level holographic context |
| `fs.go` | 571 | Concurrent workspace walk + topology |
| `incremental_scan.go` | 545 | Delta scan + entry-point heuristics |
| `code_elements.go` | 464 | CodeElement model + pattern detect |

### 2.4 Implementation status (living code — not pre-impl)

| Component | Status | Notes |
|-----------|--------|-------|
| FS full scan | **Implemented** | Concurrent, cached hashes, ignore lists |
| FS incremental scan | **Implemented** | FileCache + LocalStore per-file facts |
| Fast AST (scan) | **Implemented** | Go/Py/RS/JS/TS/Mangle; size-gated |
| Deep Cartographer | **Partial** | Go, Python, JavaScript, TypeScript and Rust have existing deep paths. C, C++, C#, Java and Rust expose shared CodeDOM declaration ranges. The new declaration evidence does not resolve native call or dependency targets (`internal/world/compiled_symbols.go:48`). |
| CodeDOM polyglot | **Implemented** | Factory registers go/py/ts/rs/mangle |
| FileScope 1-hop | **Implemented** | Go import graph strongest; other langs get sibling 0-hop |
| Holographic provider | **Implemented** | Rich for Go; basic for other langs |
| Impact priorities | **Implemented** | Depends on kernel `context_priority_file` / fallbacks |
| Git history facts | **Implemented** | Soft-fail if not a git repo |
| LSP world projection | **Implemented (Mangle-only)** | gopls etc. not wired |
| Predicate replace set | **Implemented** | `WorldPredicates` / `ApplyIncrementalResult` |
| Overall package | **~85–90%** | Production-used; multi-lang depth uneven |

---

## 3. Architecture overview

```mermaid
flowchart TB
  subgraph entry [Callers]
    CLI[cmd/nerd scan / init / chat]
    INIT[internal/init]
    SYS[internal/system factory]
    CAMP[internal/campaign]
    WRITE[VirtualStore mutation completion]
    HCS[HolographicCodeScope]
  end

  subgraph world [internal/world]
    SC[Scanner]
    FC[FileCache]
    TS[TreeSitterParser pool]
    INC[ScanWorkspaceIncremental]
    DEEP[EnsureDeepFacts]
    CART[Cartographer]
    DF[MultiLangDataFlowExtractor]
    CEP[CodeElementParser / ParserFactory]
    FSCOPE[FileScope]
    HOLO[HolographicProvider]
    LSP[lsp.Manager]
  end

  subgraph sinks [Sinks]
    K[Kernel EDB]
    DB[store.LocalStore world facts]
    MAN[.nerd/cache/manifest.json]
  end

  CLI --> SC
  CLI --> INC
  INIT --> SC
  SYS --> SC
  CAMP --> SC
  CAMP --> HOLO
  WRITE --> INC
  CLI --> AST[ASTParser partial scans]
  AST --> TS
  HCS --> FSCOPE
  HCS --> DEEP
  DEEP --> CART
  SC --> FC
  SC --> TS
  SC --> MAN
  INC --> FC
  INC --> DB
  CART --> DF
  INC --> K
  DEEP --> DB
  DEEP --> K
  FSCOPE --> CEP
  FSCOPE --> K
  HOLO --> K
  LSP --> K
```

### 3.1 Fact-flow placement

```
user_intent → perception → kernel derives next_action
                              ↑
                    world facts already in EDB
                              ↑
         Scanner / FileScope / EnsureDeepFacts / LSP
```

World does **not** decide `permitted(...)`. It **supplies EDB** so policy can derive:

- `file_exists(Path) :- file_topology(...)`
- impact / spreading activation from `code_defines` / `code_calls`
- test selection edges
- holographic retrieval for reviewers

---

## 4. Deep dive: filesystem topology

### 4.1 Core type: `Scanner`

**File:** `internal/world/fs.go`

```go
type Scanner struct {
    parserPool sync.Pool   // *TreeSitterParser
    config     ScannerConfig
}
```

Constructors:

| Func | Behavior |
|------|----------|
| `NewScanner()` | `DefaultScannerConfig()` from features + CPU bounds |
| `NewScannerWithConfig(cfg)` | Custom concurrency / ignore / AST size cap |

Config (`scanner_config.go`):

| Field | Default / source |
|-------|------------------|
| `MaxConcurrency` | `max(min(NumCPU,20),4)` or `features.FastScanWorkers()` |
| `IgnorePatterns` | `.git`, `.nerd`, `node_modules`, `vendor`, `dist`, `build`, `.next`, `target`, `bin`, `obj`, `.terraform`, `.venv`, `.cache` |
| `MaxASTFileBytes` | 2MB or `features.FastASTMaxBytes()` |

Env/config keys (via features): `NERD_FAST_SCAN_WORKERS`, `NERD_FAST_AST_MAX_BYTES`.

### 4.2 Canonical path identity (portability)

**Critical invariant:** topology facts use **workspace-relative, forward-slash** paths when possible.

```go
// fs.go — canonicalScanPath
// Store workspace-relative path so knowledge store is not machine-dependent
```

| Input | Stored identity |
|-------|-----------------|
| Path under root | `filepath.ToSlash(rel)` |
| Path outside root / Rel fail | `filepath.ToSlash(path)` (normalized absolute fallback) |

This exists so session restore and multi-machine caches do not embed `C:\...` as predicate identity.

**Known partial:** `ScanWorkspaceIncremental` directory facts and some delta `file_topology` args still use walk `path` (often absolute). Full scan path is more carefully relativized. Treat absolute-vs-relative identity as a **live hazard** for delta vs full consistency.

### 4.3 Emitted topology facts

#### `file_topology/5`

| Arg | Type | Meaning |
|-----|------|---------|
| 0 Path | string | Canonical (prefer relative) path |
| 1 Hash | string | SHA-256 hex of content |
| 2 Language | `MangleAtom` | e.g. `/go`, `/python` |
| 3 LastModified | int64 | **UnixNano** mtime |
| 4 IsTestFile | `MangleAtom` | `/true` or `/false` |

Schema: `internal/core/defaults/schemas_world.mg` — `Decl file_topology(...) bound [/string, /string, /name, /number, /name].`

Derived: `file_exists(Path) :- file_topology(Path, _, _, _, _).`

#### `directory/2`

| Arg | Meaning |
|-----|---------|
| Path | Canonical dir path |
| Name | Base name |

### 4.4 Walk algorithm (`ScanDirectory`)

1. Load `FileCache` at `.nerd/cache/manifest.json`; `Save()` on exit.
2. `filepath.Walk` with context cancel.
3. **Hard skip dirs:** `node_modules`, `vendor`, `dist`, `build`, `.git`, `.nerd`.
4. **Hidden dirs:** skip unless allowlist (`.github`, `.vscode`, `.circleci`, `.config`).
5. **Config ignore:** `isIgnoredRel` name / prefix / glob.
6. Directories → channel `dirResults` → `directory` facts (no mutex convoy).
7. Files → acquire semaphore **before** spawn (bounded workers) → hash (cache hit by size+UnixNano mtime) → `file_topology` → optional fast AST.
8. Aggregator goroutine merges file/dir channels into `ScanResult`.

`ScanResult`:

```go
type ScanResult struct {
    FileCount, DirectoryCount, TestFileCount int
    Facts []core.Fact
    Languages map[string]int
}
```

### 4.5 Language detection

`detectLanguage(ext, path)` maps extensions (go, mg/mangle/dl, py, js/ts/tsx/jsx, rs, java, c/cpp, shell, yaml, md, …) plus special basenames (`Dockerfile`, `go.mod`, `package.json`, `Cargo.toml`, …). Unknown → `"unknown"`.

Test detection (`isTestFile`): `_test.go`, `test_*.py` / `*_test.py`, `*.test.ts`, `tests/` dirs, `*Test.java`, etc.

### 4.6 FileCache (hash thrashing fix)

**File:** `cache.go`  
**Path:** `<workspace>/.nerd/cache/manifest.json`

```go
type CacheEntry struct {
    Hash    string
    ModTime int64  // UnixNano
    Size    int64
}
```

`Get` returns cached hash only if mtime **nanoseconds** and size match. Second-resolution mtime previously allowed same-second rewrites to keep stale hashes; nano comparison is intentional.

### 4.7 Incremental scan

**File:** `incremental_scan.go`  
**API:** `(*Scanner).ScanWorkspaceIncremental(ctx, root, db, opts)`

| Case | Behavior |
|------|----------|
| Empty prior FileCache | Full `ScanWorkspaceCtx`; optionally persist to `LocalStore`; set `Full=true` |
| No deltas + `SkipWhenUnchanged` | `Unchanged=true`, no facts |
| Deltas | Retract old fast facts from DB for changed/deleted; re-hash/re-parse only those; update cache/DB |

`IncrementalResult` fields: `Full`, `Unchanged`, `NewFacts`, `RetractFacts`, `ChangedFiles`, `NewFiles`, `DeletedFiles`, counts, `Duration`, `ProjectLanguage`.

**Full-scan extras** (not always on delta):

- `project_language(/lang)` majority vote over `file_topology`
- `entry_point(path)` heuristics: `main.go`, `__main__.py`, `index.js/ts`, or `symbol_graph` package/func main

Fingerprint for DB: `fmt.Sprintf("%d:%d", size, mtime.UnixNano())`.

### 4.8 Apply to kernel

**File:** `apply_incremental.go`

```go
func ApplyIncrementalResult(kernel types.Kernel, res *IncrementalResult) error
```

| `res.Full` | Action |
|------------|--------|
| true | `RemoveFactsByPredicateSet(WorldPredicateSet())` then `LoadFacts` |
| false | `RetractExactFactsBatch(RetractFacts)`; always `Retract("directory")`; `LoadFacts(NewFacts)` |

`WorldPredicates` (`world_predicates.go`):  
`file_topology`, `directory`, `symbol_graph`, `dependency_link`, holographic data-flow preds, LSP preds (`symbol_defined`, `symbol_referenced`, `code_diagnostic`, `symbol_completion`).

**Note:** `project_language`, `entry_point`, CodeDOM preds (`code_element`, …), git preds are **not** all in `WorldPredicates` — replace-set is incomplete vs all emitters (gap).

**Enforced treatment (`treatment_enforce.go`, `treatment_shadow.go`).** Orientation's `membership.json` is read once per scan through `Membership.TreatmentView`. A member file whose decision is `TreatmentDecision.Enforced()` (names-only or exclude, authority `/operator` or `/access_restriction`, artifact current, no conflict) is claimed in the walk, before the worker semaphore and before any hash, read, parse or cache entry. Names-only files get `file_metadata_only(Path, Language, LastModified, Size, Treatment)` (no hash slot is forged; `file_exists` derives from it too), and every enforced scope gets `treatment_scope(Dir, Treatment, Files, Bytes)`. Both are scanner-owned, re-derived from the walk by every scan, and never persisted (`groupFactsByPath` skips them). A full result carries them in `NewFacts`; a delta or unchanged result carries `TreatmentFacts` and `ApplyIncrementalResult` replaces the kernel rows with exactly that set, so a new or removed file in an enforced scope is visible even when the scan is `Unchanged`. A file that becomes enforced leaves the scan's file set and is retired as deleted (cache entry, DB rows, body-derived facts); one that stops being enforced is new again. Inferred rows stay shadow (`TreatmentShadow`). Not covered: the structure index, deep scan, retrieval and embedding still read these files.

### 4.9 Persist to LocalStore

**File:** `persist.go` — `PersistFastSnapshotToDB(db, facts)` groups by path via `groupFactsByPath`, upserts `WorldFileMeta`, `ReplaceWorldFactsForFile(..., "deep"|"fast", fp, inputs)`.

Global non-file facts key: `"__world_global__"`.

### 4.10 Deep scan (Cartographer layer)

**File:** `deep_scan.go` — `EnsureDeepFacts(ctx, paths, db, workers)`

- Filters to **`.go` only**
- Reuses `LocalStore` depth=`"deep"` when fingerprint matches
- Else `Cartographer.MapFile` → cache + return
- Returns `DeepResult{NewFacts, RetractFacts, FilesParsed, Duration}`

Wired by `internal/system/holographic_code_scope.go` so VirtualStore-facing scope keeps `code_defines`/`code_calls` fresh without import cycles (`core` cannot import `world`).

### 4.11 Git history

**Files:** `git_scanner.go` — `ScanGitHistory(ctx, root, depth)`; `repo_facts.go` — the scan's producer

- Soft skip if not a git repo or before the first commit
- Emits `git_history(File, Commit, Author, CommitTime, Message)` (one row per commit and file, unix-second `CommitTime`, paths relative to the workspace) and `churn_rate(File, Commits)` from `git log --numstat --relative --no-renames`
- `ScanWorkspaceIncremental` attaches them, plus `current_user` (the author name `git var GIT_AUTHOR_IDENT` resolves), to every result as `RepoFacts` over the last `RepoHistoryDepth` commits, but only when HEAD or that name moved since the scanner last measured (`RepoMeasured`)
- `ApplyIncrementalResult` replaces `GitPredicates` whole for a measured result, changed files or not; an unmeasured result leaves them alone
- Age is not stored: `policy/git_safety.mg` judges recency from `CommitTime` against `current_time`

---

## 5. Deep dive: AST and holographic projection

### 5.1 Two AST pipelines (do not conflate)

| Pipeline | Entry | Engine | Primary predicates | Used by |
|----------|-------|--------|--------------------|---------|
| **Fast scan AST** | `Scanner` → `TreeSitterParser` | tree-sitter pool | `symbol_graph` (+ mangle fast symbols) | Full/incremental workspace scan |
| **Deep map** | `Cartographer.MapFile` | `go/parser` + dataflow | `code_defines`, `code_calls`, data-flow | Deep scan, ASTParser.Go, campaigns |
| **CodeDOM** | `ParserFactory` / `CodeElementParser` | go/ast or tree-sitter | `code_element`, signatures, lang-specific | FileScope, interactive edit model |
| **Agent holographic** | `HolographicProvider` | go/ast package parse + kernel queries | *structs for prompts*, not always EDB | Campaign / review context |

`ASTParser` (`ast.go`) is a facade: Go → Cartographer; other langs → TreeSitterParser.

### 5.2 Fast path: TreeSitterParser

**File:** `ast_treesitter.go`

Holds separate `*sitter.Parser` for go, python, rust, js, ts.  
`ParseGo/Python/Rust/JavaScript/TypeScript(path, content) ([]Fact, error)` walks nodes and emits:

```
symbol_graph(SymbolID, Type, Visibility, Path, Signature)
```

Example IDs: `package:main`, `func:Foo`, `method:(*T).Bar`. Visibility `public`/`private` by capitalization heuristics.

**Scanner gate:** skip AST if test file or size > `MaxASTFileBytes` (topology still emitted).

Mangle fast path: `extractMangleSymbolFacts` (not full LSP).

### 5.3 Deep path: Cartographer

**File:** `cartographer.go`

```go
type Cartographer struct {
    dataFlowExtractor *MultiLangDataFlowExtractor
}
```

`MapFile`:

- `.go` → `mapGoFile` with `go/parser.ParseFile` + `ast.Inspect`
- else → `(nil, nil)` (unsupported for deep symbol map)

Emits:

| Predicate | Args (conceptual) |
|-----------|-------------------|
| `code_defines` | File, Symbol atom (`pkg.Type.Method`), Type (`/function`/`/struct`/`/interface`/`/type`), StartLine, EndLine |
| `code_calls` | Caller atom, Callee atom |
| + data-flow | via extractor (best-effort; errors do not fail symbol extraction) |

Supported languages for **data flow** (extractor): go, python, typescript, javascript, rust — even though `MapFile` only invokes deep Go AST for symbols. Multi-lang data flow is reachable via `ExtractDataFlow` / tests / future wiring.

### 5.4 Data-flow facts (Go-native)

**File:** `dataflow.go` — scope-range heuristics, **not** full CFG.

Emits (among others):

| Predicate | Intent |
|-----------|--------|
| `assigns` | Var + type class + file + line |
| `guards_return` / `guards_block` | nil/error checks |
| `guard_dominates` | early-return domination range |
| `uses` | reads/derefs in function |
| `call_arg` | call argument flows |
| `safe_access` | language-specific safe patterns |
| `function_scope` | function line bounds |
| `error_checked_return` / `error_checked_block` | err handling patterns |

Limits: skip non-`.go`; skip files > 5MB; single-read TOCTOU mitigation.

`DataFlowCache` (`dataflow_cache.go`): disk cache of serialized facts with version + invalidate APIs + hit-rate stats.

Multi-lang extractors: `dataflow_python.go`, `dataflow_javascript.go`, `dataflow_rust.go`, orchestrated by `dataflow_multilang.go`.

### 5.5 CodeDOM: CodeElement + ParserFactory

C and C++ declaration views use `.h` for the C grammar and `.hpp`, `.hh`,
`.hxx`, and `.h++` for the C++ grammar. The dialect keeps prototypes,
definitions, variables, named types, and lexical namespace and type owners.
C# covers block and file-scoped namespaces, types, methods, and member
declarations. Overloads have distinct file-scoped addresses. These
views provide declaration evidence only. The model uses no preprocessor
configuration, project build, or semantic name resolution for these files
(`internal/world/codemodel/model.go:300`,
`internal/world/codemodel/compiled.go:53`,
`internal/world/codemodel/compiled_c_family.go:19`,
`internal/world/codemodel/compiled_csharp.go:5`).

**Interface** (`parser_interface.go`):

```go
type CodeParser interface {
    Parse(path string, content []byte) ([]CodeElement, error)
    SupportedExtensions() []string
    EmitLanguageFacts(elements []CodeElement) []core.Fact  // Stratum 0
    Language() string
}
```

**Stratified bridge pattern** (documented in source): language facts (e.g. `go_struct`, `py_decorator`) bridge in Mangle to semantic archetypes (`is_data_contract`, …).

`CodeElement` fields: `Ref`, `Type`, `File`, `StartLine`/`EndLine`, `Signature`, `Body`, `Parent`, `Visibility`, `Actions`, `Package`, `Name`.

`ToFacts()` → `code_element`, `element_signature`, `element_visibility`, optional `element_parent`, `code_interactable`.

`DefaultParserFactory` registers: Go, Mangle, Python, TypeScript, Rust.

Pattern detection (`DetectCodePatterns`): generated code, CGo, build tags, API patterns → pattern facts.

### 5.6 FileScope (1-hop CodeDOM session)

**File:** `scope.go`

When `Open(path)`:

**Go:**

1. Detect `module` from `go.mod`
2. Include all non-test package siblings (0-hop)
3. Resolve outbound imports (module-local packages)
4. Find inbound importers (walk project)
5. Parse all in-scope files via factory → `Elements`
6. `emitScopeFacts` if callback set: `active_file`, `file_in_scope`, element facts
7. Encoding diagnostics (BOM, mixed endings, invalid UTF-8) recorded as diagnostic facts

**Non-Go:** active file + same-extension siblings; load via factory; no full import graph.

Thread safety: `mu`, `diagMu`, `cbMu` for concurrent read vs diagnostic/callback updates.

Also exposes `GetCoreElement` / `toCoreElement` for `core.CodeElement` VirtualStore surface.

### 5.7 HolographicProvider (agent X-ray)

**File:** `holographic.go`

`HolographicContext` aggregates:

- package siblings, signatures, types, constants, imports
- architectural layer/module/role heuristics from path
- dependency importers / external deps
- call graph + related entities from kernel
- test presence, TODO count, complexity hints
- `PrioritizedCallers` + `ImpactPriority` (impact path)

`GetContext` / `GetContextWithContext`: Go builds full package parse (cap **100** package files); non-Go basic architecture only.

**Impact path** (`holographic_formatting.go` helpers + `holographic_impact.go`):

1. Base context
2. Query `context_priority_file` or `relevant_context_file`
3. Resolve top **10** callers, body capped **50** lines each
4. Format for prompt injection

Used heavily by campaign / assault / edge-case detectors.

### 5.8 Test dependency graph

**File:** `test_dependency.go`  
Implements `codedom.TestDependencyAnalyzer`.

Phases: identify test files → test funcs → dependency edges (kernel queries + path heuristics). Enables smart test selection when wired through codedom tools.

### 5.9 LSP subpackage

**File:** `internal/world/lsp/manager.go`  
**CLI:** `nerd mangle-lsp` (`cmd/nerd/cmd_mangle_lsp.go`)

- Owns `mangle.LSPServer` + engine
- `Initialize` indexes workspace
- `ProjectToFacts` → `symbol_defined`, `symbol_referenced`, `code_diagnostic`
- Batch APIs for shards; `ServeStdio` for editors
- Extensibility documented for gopls — **not implemented**

---

## 6. Public surface (selected)

### 6.1 Constructors / entrypoints

| Symbol | File |
|--------|------|
| `NewScanner` / `NewScannerWithConfig` | `fs.go` |
| `DefaultScannerConfig` | `scanner_config.go` |
| `ScanWorkspace` / `ScanWorkspaceCtx` / `ScanDirectory` | `fs.go` |
| `ScanWorkspaceIncremental` | `incremental_scan.go` |
| `ApplyIncrementalResult` | `apply_incremental.go` |
| `PersistFastSnapshotToDB` | `persist.go` |
| `EnsureDeepFacts` | `deep_scan.go` |
| `ScanGitHistory` | `git_scanner.go` |
| `NewCartographer` / `MapFile` | `cartographer.go` |
| `NewASTParser` / `Parse` | `ast.go` |
| `NewTreeSitterParser` | `ast_treesitter.go` |
| `NewDataFlowExtractor` / `ExtractDataFlow` | `dataflow.go` |
| `NewMultiLangDataFlowExtractor` | `dataflow_multilang.go` |
| `NewFileCache` | `cache.go` |
| `NewFileScope` / `Open` / `Refresh` | `scope.go` |
| `DefaultParserFactory` / `Register` / `Parse` | `parser_factory.go` |
| `NewCodeElementParserWithRoot` | `code_elements.go` |
| `NewHolographicProvider` / `GetContext` / `BuildWithImpactPriorities` | `holographic*.go` |
| `NewTestDependencyBuilder` | `test_dependency.go` |
| `WorldPredicates` / `WorldPredicateSet` | `world_predicates.go` |
| `lsp.NewManager` / `Initialize` / `ProjectToFacts` | `lsp/manager.go` |

### 6.2 Type aliases (cycle break)

```go
// types.go
type Fact = types.Fact
type MangleAtom = types.MangleAtom
// graph_interface.go
type GraphQuery = types.GraphQuery
```

Canonical definitions live in `internal/types` so `world` and `core` do not import each other circularly. Some APIs still take `[]core.Fact` where historical.

---

## 7. Integration map (callers)

| Caller | How world is used |
|--------|-------------------|
| `cmd/nerd/cmd_init_scan.go` | `NewScanner` full topology |
| `cmd/nerd/cmd_instruction.go` | Serialized `Scanner.Refresh` |
| `cmd/nerd/chat/helpers_scan.go` | Incremental apply + `EnsureDeepFacts` |
| `cmd/nerd/chat/session_boot.go` | Scanner construction |
| `cmd/nerd/chat/process_sync.go` / `process_dream_delegation.go` | Apply incremental after edits |
| `cmd/nerd/cmd_campaign.go` + chat campaign | Scanner + HolographicProvider |
| `internal/init` | Scanner during init |
| `internal/system/factory.go` | Scanner with config in boot context |
| `internal/system/holographic_code_scope.go` | FileScope + EnsureDeepFacts for VS/scope |
| `internal/campaign/*` | Scanner, holographic, edge cases |
| `internal/system/world_refresh.go` | Post-write incremental refresh using the boot scanner |
| `internal/shards/system/campaign_runner.go` | Scanner + holographic |
| `cmd/nerd/cmd_mangle_lsp.go` | `world/lsp` |

Fact-flow: after scan, facts enter kernel; VirtualStore/CodeScope use deep facts for holographic retrieval; policy rules in core schemas consume topology/symbols.

---

### 7.1 One live scanner owns the fast world

`world_model_ingestor` is retired: its factory, startup facts, activation rules,
profile and resident loop are removed. Its topology, symbols and import edges
come from the existing Scanner and its per-file cache. The former diagnostic
slice had no producer; optional interpretation had no source of unhandled cases.
No diagnostic or semantic producer is being replaced by an empty success claim.

Test-file symbols were the coverage difference. Both full and incremental scans
now parse test symbols in the same pass as other member files, under the existing
configured AST byte bound. Go review measurements remain limited to non-test
files. Oversized Go tests retain header-only package/import extraction. Each
manifest entry records test-symbol coverage; an older manifest schedules only
its unchanged tests for one delta refresh, without another full scan.

`Scanner.Refresh` holds cancellable exclusive ownership across observation,
kernel application and the session's knowledge publication. Cortex installs
the publisher before its boot scan; explicit chat/CLI refreshes, delegation
preparation and post-write refreshes share this entry point. Returned deltas
must not be published independently after the call. Deep and partial chat
scans hold `Scanner.WithRefreshLock` across their observation, cache/kernel
updates and graph transaction, so they cannot overtake a fast refresh either.
VirtualStore observes `modified` or `file_deleted` in action results and modular tool completion
facts and invokes the attached scanner before returning from the completion
boundary. Explicit `update_world_model` executes that same callback and reports
failure when no scanner is attached. It no longer emits an unconsumed trigger.
Fast world rows are persisted by Scanner; knowledge facts and link projection
use the same live result within its ownership. Deep, scope, repository and LSP ownership
remain separate as defined in `world_predicates.go`.

Consumers retain canonical workspace-relative identities: `file_in_project`
reads topology, expert task complexity reads symbols, and impact/activation
rules read resolved dependency edges. `RefreshStats` exposes full, delta and
unchanged refresh counts plus publication failures, pending publication and the
latest elapsed scan/apply/publish time (excluding admission wait). A failed
post-write refresh reports stale context through the action output and Glass Box;
it cannot undo the write that already landed.

The authored production regression boots a real Cortex, routes a permitted write,
checks replacement of old symbols and import edges, checks test symbols and
impact derivation, and requires one boot full scan followed by deltas through both the action router and modular registry. Its
execution and timing measurements remain pending. The legacy-manifest regression
requires a one-file delta followed by an unchanged result.

Publication is an idempotent acknowledgement after world application. The
scanner retains at most one failed result and its target kernel; no newer
observation may advance the cache until that result applies and publishes.
An otherwise unchanged refresh first retries pending publication. Cold-fact
mirroring and graph replacement are both attempted, with joined errors, so a
mirror failure cannot suppress source retirement. A publication error says the
world was applied and publication remains pending; `WorldApplied` and
`Published` describe successful result receipts. Graph retirement continues to
use `VirtualStore.ReplaceLinkFacts` and the existing ownership-filtered
`LocalStore.ReplaceWorldLinks` transaction. No revision schema or second scanner
is needed for ordering within this scanner.

The lock order is scanner ownership, then VirtualStore/store/kernel operations.
The publisher must never reenter scanner refresh, update, statistics or publisher
configuration methods. Admission honors context cancellation. A failed receipt
is owned by the scanner and is not returned for independent replay by callers.
Retry never re-executes the mutation that produced the observation.

This receipt lives only in memory. A process failure after cache persistence
can still require an authoritative ownership-scoped graph reconciliation;
startup does not claim durable replay or removal of unsupported historical
edges. Transactions do not span filesystem, cache, kernel, cold storage and
graph. Separate scanners/processes sharing a database are outside the session
ordering guarantee, and low-level scan/projection APIs do not acquire it
automatically. Deep/partial scans retain their existing error/retry contracts;
the shared lock establishes ordering, not durable recovery for those paths.

The publication regression requires a resolved import cached and applied before
a paused publication, a canceled competing observation, a queued newer removal,
an unrelated-file delta, an unchanged control, later re-addition, deletion,
manual-edge preservation and a reopened graph. The Cortex regression requires
SQL failure through both action and modular-tool completion, visible pending
status, repeated failure without a new scan, and successful replay on unchanged
source. These are authored acceptance cases; runtime and fail-before evidence
remain outstanding.

### 7.2 Complete package parses for holographic context

Go package extraction visits every non-test Go file in the directory; there is
no file-count cutoff. The existing directory fingerprint and package cache
reuse the complete parse until a sibling changes. Cancellation and the existing
oversized/malformed-file omission reporting still apply; prompt rendering has
its own kernel-derived budget and visible remainder. Stored signatures, types,
constants, imports and local references are built from the complete parse pool.

The 110-file regression checks every signature, tail-file imports, a cache hit,
and invalidation after a tail-file edit. `BenchmarkWholeSessionPackage` measures
cold extraction and warm context retrieval on `internal/session`. These cases
are authored; costs and fail-before execution have not yet been measured.

---

## 8. Concurrency model

| Mechanism | Where |
|-----------|-------|
| Worker pool + semaphore | `ScanDirectory`, incremental parse, deep scan |
| Channel aggregation (no result mutex) | `ScanDirectory` file/dir results |
| `sync.Pool` of TreeSitterParser | Scanner fast AST |
| RWMutex | FileCache, FileScope, LSP Manager, TestDependencyBuilder |
| Context cancellation | Scans, holographic, deep |

Invariant: acquire semaphore **before** spawning walk workers (prevents unbounded goroutines).

---

## 9. Observability

Logging category: `logging.CategoryWorld` (`"world"`).

Convenience: `logging.World`, `WorldDebug`, `WorldWarn`; timers via `logging.StartTimer(CategoryWorld, name)` on ScanWorkspace / ScanDirectory / FileScope.Open.

Metrics are log-based (file counts, cache hits/misses, fact counts, durations) — no separate Prometheus surface in-package.

---

## 10. Safety notes (world-local)

- Read-only by design for scanning (git via `git log` subprocess).
- Ignores heavy trees to avoid DoS of the agent runtime.
- Caps: AST size, dataflow file size 5MB, holographic package file count 100, prioritized callers 10.
- Encoding diagnostics rather than silent mis-parse.
- Does **not** implement constitutional `permitted` — consumers must gate side effects elsewhere.

---

## 11. Gaps pointer

See `03-GAP-ANALYSIS.md` for full matrix. Headline gaps:

1. Compiled-language declaration ranges share CodeDOM. General compiled-language call, reference and dependency resolution remain unavailable.
2. Incremental path identity absolute vs full-scan relative.
3. `WorldPredicates` incomplete vs all emitted predicates.
4. LSP multi-language (gopls) not built.
5. Production refresh regressions require execution: boot/write fact coverage, legacy test-symbol migration, and duplicate-full-scan counters.
6. `dependency_link` in predicate list but sparse production emission.

---

## 12. Non-goals of this corpus

- Reimplementing scanners
- Product vision for sibling-platform/foreign-product-surface terms
- Exhaustive line-by-line commentary of every parser switch case

---

## 13. Verify

```powershell
go test ./internal/world/...
go test ./internal/world/lsp/...
```

Optional integration touchpoints:

```powershell
go test ./internal/system/... -count=1
go test ./internal/init/... -count=1
```

## Import target membership refresh

On an admitted file addition or deletion, the incremental scanner compares
cached import facts with resolution under the current complete file index
(`internal/world/incremental_imports.go:61`). The prior-fact query is a
context-aware read through a borrowed store handle; cursor/decode/query failures
stop this preparation. Only admitted, otherwise unqueued importers whose resolved
facts differ join the regular parse/retract/persist pipeline
(`internal/world/incremental_scan.go:415`). This refreshes `import_unit`,
`file_unit` and `imports_project_file` together, including unresolved-to-local
and last-target-to-external transitions. Since the import graph is held in
factors (below), a file joining or leaving a package that already has a member
changes no importer's rows: only a unit's first or last member does. Body-only changes retain the existing
incremental path; this contract does not generalize to arbitrary resolver or
module-identity changes without file membership changes.

Without a facts DB, a manifest cannot supply the previous import graph to
retract. The scanner stages a full census (`internal/world/incremental_scan.go:324`)
and compares current import resolution with resolution against the previous file
set (`internal/world/incremental_imports.go:26`). If resolution differs, or a
removed possible importer/touched module leaves it unknown, the result is a full
replacement retaining changed/new/deleted path reporting. Other additions retain
the established delta contract. A successful replacement prunes only deleted
entries within its scan root; other roots' entries in a shared manifest are
preserved (`internal/world/incremental_imports.go:18`). This adds a full census
cost to no-database membership scans. Unchanged and body-only scans retain their
existing behavior.

`internal/world/incremental_import_membership_test.go:34` compares actual kernel
application and persisted importer rows with fresh full scans. Each addition and
deletion has an independent correct baseline, in persisted, reopened and
no-database modes. Negative controls cover test-only, excluded and unrelated
files, body edits and external imports. `internal/world/incremental_import_failure_test.go:17`
checks prior-fact and importer-read failures, replacement-census failure and
cancellation, unchanged generations and successful retries; the shared-manifest
control is at `:132`. Focused and repeated race checks, the full suite, build
and vet pass. These are offline
scanner/kernel tests, not live model or full-recurse qualification.

---

*End of IMPLEMENTED_SPEC — living document, last verified 2026-07-13.*

## Rescans apply as net deltas

`ApplyIncrementalResult` (`internal/world/apply_incremental.go:12`) retracts only
the facts a rescan does not assert again (`notReasserted`, `:133`) and adds only
the new ones, so the kernel ends with exactly the facts a retract-all-then-assert
would leave while the evaluation after it is incremental. Measured on a rescan of
654 importers: a 9.5 s full evaluation became a 2.3 s incremental one.

## Fast snapshot persistence is one transaction

`PersistFastSnapshotToDBInRoot` (`internal/world/persist.go:29`) writes a full
fast snapshot in one transaction and returns an error when it fails, where it
used to log per file and report success.
`TestPersistFastSnapshotToDB_WritesWholeSnapshotOrReports`
(`internal/world/persist_batch_test.go:32`) holds that;
`BenchmarkPersistFastSnapshotToDB` (`:59`) measured 4.26 s -> 0.21 s for 2000
files.

Not built: `world_facts` carries four indexes, one of which duplicates the
primary key's leading column, and `cold_storage` mirroring rewrites unchanged
rows. Both are measured costs (7 s and 5.5 s on a 284k-row rescan) left for a
schema migration.

## A file's rows are asked for, not found in a copy of the relation

The holographic context of a file reads only that file's rows, through the
kernel's argument index (`BoundQuery`, `internal/core/query_bound.go:17`): the
importers of its package (`applyDirectImporters`,
`internal/world/holographic_dependencies.go:76`), its declarations and the call
edges at them (`queryRelationshipsWithContext`,
`internal/world/holographic.go:1356`), and the spans of its callers
(`attachDeclaredSpans`, `internal/world/holographic_impact.go:111`). Each used
to copy the whole relation and filter it, for every file the model opened; one
copy of `dependency_link` at this repository's size measured 135 ms, 80 MB and
a million allocations against 57 microseconds for the indexed rows
(BenchmarkDependencyRowsOfOneFile in `internal/core/query_bound_test.go`).

A call edge belongs to a file when its caller or its callee is one of the
file's symbols. The walk matched with a substring test, so a symbol that
prefixes another was credited with the other's edges and the counts behind the
prompt's remainder were inflated
(TestHolographicCallGraph_CountsOnlyEdgesOfTheFilesOwnSymbols,
`internal/world/holographic_exact_edges_test.go`).

## The test-impact graph keeps file-level edges unexpanded

`TestDependencyBuilder` (`internal/world/test_dependency.go`) records call
edges as they are and a file-level dependency (a test file imports a file, or
shares a Go package directory with it) as the pair of files
(`addFileLevelDependency`, `:371`), over an index of elements by file built once
(`indexElements`, `:327`). An edit is matched against a test's file-level edges
only for the files it touched (`fileLevelRefs`, `:411`). The earlier builder
expanded every such pair into test-function-by-element edges at build time,
rescanning every element per pair and scanning a test's edge list per insert;
its answers are kept as the oracle in
`internal/world/test_dependency_equivalence_test.go`.

## A retaken spec measurement applies as its difference

`applySpecFacts` (`internal/world/spec_facts.go:458`) reads the spec rows the
kernel holds, retracts those the new measurement lacks and loads those it does
not hold. The measurement is whole and is retaken after any document or code
edit; replacing it whole made the kernel see about 151k changed rows for a
two-row difference (TestSpecFacts_ARetakenMeasurementAppliesAsItsDifference,
`internal/world/spec_facts_delta_test.go`).

Not built: an edit that removes a turn's `modified` and `coder_target` rows
still costs the incremental evaluator 1.1-1.5 s to re-derive about 3,300
over-deleted context and impact rows (kernel log: "6 changed rows ... 3298
over-deleted ... re-derive 1.46s; costliest heads: coder_include_in_context,
coder_context_priority, coder_impacted_1").

## The import graph is stored in factors

"File X imports file Y" is two relations, never one row per pair
(`internal/core/defaults/schemas_world.mg`, `file_unit` and `import_unit`):
`import_unit(File, Unit)` is one row per in-workspace import a file makes, and
`file_unit(File, Unit)` is one row per file that an import can reach. A unit is
what an import statement names: a Go package's import path (its non-test files
are the members, `goUnitOfDir`, `internal/world/dependency_links.go:242`), or
the file itself for languages whose import names one file (`unitOfFile`,
`:261`). A member that names its own unit gets no row (`importedUnits`, `:278`).
`dependency_link` keeps only the raw rows a parser emits (`pkg:`, `mod:` and
`crate:` tokens with the import path).

Every reader joins the two with its bound side first: the policy rules
(`impacted`, `coder_impacted_*`, `symbol_reachable`, `context_priority`,
`test_depends_on`, the reviewer's coupling and layer rules), the import-cycle
measurement, which runs Tarjan over the file-unit-file graph
(`ImportCycleFacts`, `internal/world/import_cycles.go:40`), the test-impact builder
(`internal/world/test_dependency.go`), the shadow simulation, the proof trace
and the chat dependency context. A file's dependent count is its unit's
importer count, aggregated once per unit.

The stored product was one `dependency_link` and one `file_imports` row from
each importer to every file of the imported package: 225,604 rows of each on
this repository, 78% of the 582k fast-depth rows the kernel loads at boot, and
it grew with files times package size. `TestImportUnits_JoinEqualsTheStoredProduct`
(`internal/world/import_units_equivalence_test.go`) holds the join to the
product the earlier resolver emitted. A fact cache written before the change is
restaged once on the next scan (`importRefreshPaths`,
`internal/world/incremental_imports.go:71`).

### Structure snapshots

CodeDOM text hits require raw content identity with the indexed bytes.
A moving source is recorded as a deficit
(`internal/world/structure_queries.go:119`,
`internal/world/structure_evidence_test.go:283`). Ref reassignment preserves
records retained by earlier readers
(`internal/world/structure_index.go:162`). Within the root Go module, an
imported call uses the complete import path. Same-directory calls also
discriminate package names and test declarations (`:717`).

### Compiled language declaration model

The common compiled reader emits syntax-declared owners, file-scoped keys,
overload discriminators, normalized spans and revisions for C, C++, C#, Java
and Rust (`internal/world/codemodel/compiled.go:49`). Line-ending equality,
lowercase .h syntax deficits, and uppercase .C/.H dispatch are tested
(`internal/world/codemodel/compiled_java_rust_test.go:45`, `:115`).
CodeDOM renders a declaration's own bytes and rejects structural mutation
through the new read-only models
(`internal/world/codemodel/model.go:415`,
`internal/tools/codedom/element_edit.go:186`,
`internal/tools/codedom/compiled_edit_capability_test.go:9`).
