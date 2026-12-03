// Package main implements the predicate corpus builder tool for creating a baked-in
// database of all Mangle predicates with their signatures, types, categories, and
// usage examples. This corpus enables schema validation and JIT predicate selection.
//
// Usage: go run ./cmd/tools/predicate_corpus_builder
//
// (This tool does not use sqlite-vec; no CGO flags needed.)
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codenerd/cmd/tools/internal/corpusoutput"
	"codenerd/internal/mangle"
	"codenerd/internal/sqlitepath"
	"codenerd/internal/store"

	_ "github.com/mattn/go-sqlite3"
)

const (
	// outputPath for the generated database
	outputPath = "internal/core/defaults/predicate_corpus.db"

	// schemasDir for the schema files directory
	schemasDir = "internal/core/defaults"

	// policyDir for the policy directory (IDB rules - multiple files)
	policyDir = "internal/core/defaults/policy"

	// skillPath for mangle-programming skill resources
	skillPath = ".agents/skills/mangle-programming"

	// promptAtomsMangleDir for mangle prompt atom examples
	promptAtomsMangleDir = "internal/prompt/atoms/mangle"
)

// PredicateEntry represents a single predicate definition.
type PredicateEntry struct {
	Name               string
	Arity              int
	Type               string // "EDB" or "IDB"
	Category           string // e.g., "core", "shard", "campaign", "safety"
	Description        string
	SafetyLevel        string // "safe", "requires_binding", "negation_sensitive", "stratification_critical"
	Domain             string // For JIT selection: "core", "shard_coder", "campaign", etc.
	Section            string // Source section header
	SourceFile         string
	ArgumentDefs       []ArgumentDef
	ActivationPriority int // Priority for ActivationEngine spreading activation (0-100, default 50)
	SerializationOrder int // Order for FactSerializer output (1=first, default 100)
}

// ArgumentDef represents a single argument of a predicate.
type ArgumentDef struct {
	Position        int
	Name            string
	Type            string // "atom", "string", "number", "list", "map", "any"
	IsBoundRequired bool
}

// ErrorPattern represents a common error pattern for repair guidance.
type ErrorPattern struct {
	Name             string
	ErrorRegex       string
	CauseDescription string
	FixTemplate      string
	Severity         string // "silent_failure", "parse_error", "runtime_error"
}

// PredicateExample represents an example usage pattern.
type PredicateExample struct {
	PredicateName string
	ExampleCode   string
	Explanation   string
	IsCorrect     bool   // true = good example, false = anti-pattern
	ErrorType     string // For anti-patterns: what error this causes
	Source        string
}

func main() {
	// -check parses the .mg corpus and compares it against the committed
	// database without writing anything, so CI can fail on drift. See check.go
	// for why a byte comparison cannot do this job.
	checkOnly := flag.Bool("check", false, "Check the database for predicate drift without writing it")
	output := flag.String("output", outputPath, "SQLite corpus destination or source for -check")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "ERROR: unexpected arguments to predicate corpus builder")
		os.Exit(2)
	}

	fmt.Println("=================================================")
	if *checkOnly {
		fmt.Println("  PREDICATE CORPUS DRIFT CHECK")
	} else {
		fmt.Println("  PREDICATE CORPUS BUILDER")
	}
	fmt.Println("  Mangle Schema & Self-Healing System")
	fmt.Println("=================================================")
	fmt.Println()

	// Step 1: Parse schemas*.mg files for EDB declarations
	fmt.Println("[1/5] Parsing schema files for EDB declarations...")
	edbPredicates, err := parseSchemasDir(schemasDir)
	if err != nil {
		fmt.Printf("ERROR: Failed to parse schemas: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("      Found %d EDB predicates\n", len(edbPredicates))

	// Step 2: Parse policy directory for IDB rules (derived predicates)
	fmt.Println("[2/5] Parsing policy directory for IDB rules...")
	idbPredicates, err := parsePolicyDir(policyDir)
	if err != nil {
		fmt.Printf("ERROR: Failed to parse policy: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("      Found %d IDB predicates\n", len(idbPredicates))

	if len(edbPredicates) == 0 || len(idbPredicates) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: schema and policy sources must each contribute predicates")
		os.Exit(1)
	}

	// Step 3: Merge and deduplicate
	fmt.Println("[3/5] Merging and deduplicating predicates...")
	allPredicates := mergePredicates(edbPredicates, idbPredicates)
	fmt.Printf("      Total unique predicates: %d\n", len(allPredicates))

	if *checkOnly {
		os.Exit(runDriftCheck(*output, allPredicates))
	}

	// Step 4: Create error patterns from AI failure modes
	fmt.Println("[4/6] Creating error patterns...")
	errorPatterns := createErrorPatterns()
	fmt.Printf("      Created %d error patterns\n", len(errorPatterns))

	// Step 5: Extract examples from skill resources
	fmt.Println("[5/6] Extracting examples from mangle-programming skill...")
	examples := extractExamplesFromSkill(skillPath)
	examples = append(examples, extractExamplesFromSkill(promptAtomsMangleDir)...)
	fmt.Printf("      Found %d predicate examples\n", len(examples))

	fmt.Println("[6/6] Building predicate corpus...")
	if err := buildPredicateCorpus(context.Background(), *output, allPredicates, errorPatterns, examples); err != nil {
		fmt.Printf("ERROR: Failed to build predicate corpus: %v\n", err)
		os.Exit(1)
	}

	if info, err := os.Stat(*output); err == nil {
		fmt.Printf("  Database size: %.2f KB\n", float64(info.Size())/1024)
	}
	fmt.Println()
	fmt.Println("=================================================")
	fmt.Println("  PREDICATE CORPUS BUILD COMPLETE")
	fmt.Printf("  Output: %s\n", *output)
	fmt.Println("=================================================")
}

func buildPredicateCorpus(ctx context.Context, path string, predicates []PredicateEntry, errorPatterns []ErrorPattern, examples []PredicateExample) error {
	if len(predicates) == 0 {
		return fmt.Errorf("no predicates extracted")
	}
	return corpusoutput.BuildSQLite(ctx, path, createDatabase, func(db *sql.DB) error {
		if err := populateDatabase(db, predicates, errorPatterns, examples); err != nil {
			return err
		}
		printSummary(db)
		return nil
	})
}

// parsePolicyDir parses all .mg files in a directory and extracts IDB rule heads.
func parsePolicyDir(dirPath string) ([]PredicateEntry, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory: %w", err)
	}

	var allPredicates []PredicateEntry
	seen := make(map[string]bool) // Deduplicate across files

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".mg") {
			continue
		}

		filePath := filepath.Join(dirPath, entry.Name())
		predicates, err := parsePolicyFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("parse policy %s: %w", filePath, err)
		}

		for _, p := range predicates {
			key := fmt.Sprintf("%s/%d", p.Name, p.Arity)
			if !seen[key] {
				seen[key] = true
				allPredicates = append(allPredicates, p)
			}
		}
	}

	return allPredicates, nil
}

// parsePolicyFile parses a single policy .mg file and extracts IDB rule heads.
func parsePolicyFile(path string) ([]PredicateEntry, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	unit, err := mangle.ParseUnit(strings.NewReader(string(content)))
	if err != nil {
		return nil, fmt.Errorf("invalid Mangle source: %w", err)
	}

	lines := strings.Split(string(content), "\n")

	metadata := make(map[ast.PredicateSym]PredicateEntry)

	currentSection := "unknown"

	// Regex for rule heads: predicate_name(args) :-
	rulePattern := regexp.MustCompile(`^([a-z_][a-z0-9_]*)\s*\(([^)]*)\)\s*:-`)
	sectionPattern := regexp.MustCompile(`^#\s*SECTION\s*(\d+[A-Z]?):\s*(.+)`)
	priorityPattern := regexp.MustCompile(`#\s*Priority:\s*(\d+)`)
	serializationPattern := regexp.MustCompile(`#\s*SerializationOrder:\s*(\d+)`)

	for i, line := range lines {
		line = strings.TrimSpace(line)

		// Track section headers
		if matches := sectionPattern.FindStringSubmatch(line); matches != nil {
			currentSection = matches[2]
			continue
		}

		// Parse rule heads
		if matches := rulePattern.FindStringSubmatch(line); matches != nil {
			name := matches[1]
			argsStr := matches[2]
			args := countArgs(argsStr)

			symbol := ast.PredicateSym{Symbol: name, Arity: args}
			if _, ok := metadata[symbol]; ok {
				continue
			}

			// Extract priority annotations from nearby comments (look up to 5 lines back)
			activationPriority := inferActivationPriority(name, currentSection)
			serializationOrder := 100
			for j := i - 1; j >= 0 && j > i-5; j-- {
				commentLine := lines[j]
				if matches := priorityPattern.FindStringSubmatch(commentLine); matches != nil {
					if p, err := strconv.Atoi(matches[1]); err == nil {
						activationPriority = p
					}
				}
				if matches := serializationPattern.FindStringSubmatch(commentLine); matches != nil {
					if s, err := strconv.Atoi(matches[1]); err == nil {
						serializationOrder = s
					}
				}
			}

			entry := PredicateEntry{
				Name:               name,
				Arity:              args,
				Type:               "IDB",
				Category:           categoryFromSection(currentSection),
				Description:        extractDescription(lines, i),
				SafetyLevel:        inferSafetyLevel(name, currentSection),
				Domain:             sectionToDomain(currentSection),
				Section:            currentSection,
				SourceFile:         filepath.Base(path),
				ActivationPriority: activationPriority,
				SerializationOrder: serializationOrder,
			}
			metadata[symbol] = entry
		}
	}

	seen := make(map[ast.PredicateSym]bool)
	var predicates []PredicateEntry
	for _, clause := range unit.Clauses {
		symbol := clause.Head.Predicate
		if clause.Premises == nil || seen[symbol] {
			continue
		}
		seen[symbol] = true
		entry, ok := metadata[symbol]
		if !ok {
			entry = unannotatedEntry(path, symbol, "IDB")
		}
		predicates = append(predicates, entry)
	}
	return predicates, nil
}

// countArgs counts the number of arguments in an argument string.
func countArgs(argsStr string) int {
	if strings.TrimSpace(argsStr) == "" {
		return 0
	}
	parts := splitArguments(argsStr)
	count := 0
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			count++
		}
	}
	return count
}

// extractExamplesFromSkill extracts predicate examples from mangle-programming skill files.
func extractExamplesFromSkill(skillDir string) []PredicateExample {
	entries, err := os.ReadDir(skillDir)
	if err != nil {
		fmt.Printf("      Skipping %s: %v\n", skillDir, err)
		return nil
	}

	var relFiles []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			if name == "references" {
				refEntries, refErr := os.ReadDir(filepath.Join(skillDir, name))
				if refErr == nil {
					for _, re := range refEntries {
						if !re.IsDir() && (strings.HasSuffix(re.Name(), ".md") || strings.HasSuffix(re.Name(), ".yaml")) {
							relFiles = append(relFiles, filepath.Join(name, re.Name()))
						}
					}
				}
			}
			continue
		}
		if strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".yaml") {
			relFiles = append(relFiles, name)
		}
	}
	sort.Strings(relFiles)

	var examples []PredicateExample
	for _, file := range relFiles {
		path := filepath.Join(skillDir, file)
		content, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("      Skipping %s: %v\n", file, err)
			continue
		}

		fileExamples := extractExamplesFromMarkdown(string(content), file)
		examples = append(examples, fileExamples...)
		if len(fileExamples) > 0 {
			fmt.Printf("      Extracted %d examples from %s\n", len(fileExamples), file)
		}
	}

	return examples
}

// extractExamplesFromMarkdown extracts Mangle code blocks from markdown.
func extractExamplesFromMarkdown(content, source string) []PredicateExample {
	var examples []PredicateExample

	// Find all ```mangle and ```mangle-rejected code blocks
	lines := strings.Split(content, "\n")
	inCodeBlock := false
	fenceAntiPattern := false
	var currentBlock strings.Builder
	var blockContext string
	isAntiPattern := false

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Track context (headers before code blocks)
		if strings.HasPrefix(line, "#") && !inCodeBlock {
			blockContext = strings.TrimSpace(strings.TrimLeft(line, "#"))
			isAntiPattern = strings.Contains(strings.ToLower(blockContext), "wrong") ||
				strings.Contains(strings.ToLower(blockContext), "anti") ||
				strings.Contains(strings.ToLower(blockContext), "bad") ||
				strings.Contains(strings.ToLower(blockContext), "incorrect") ||
				strings.Contains(strings.ToLower(blockContext), "hallucination")
		} else if !inCodeBlock && strings.HasPrefix(trimmed, "- id:") {
			blockContext = strings.TrimSpace(strings.TrimPrefix(trimmed, "- id:"))
			isAntiPattern = strings.Contains(strings.ToLower(blockContext), "anti") ||
				strings.Contains(strings.ToLower(blockContext), "error")
		}

		if strings.HasPrefix(trimmed, "```mangle") {
			inCodeBlock = true
			fenceAntiPattern = strings.HasPrefix(trimmed, "```mangle-rejected")
			currentBlock.Reset()
			continue
		}

		if inCodeBlock && strings.HasPrefix(trimmed, "```") {
			inCodeBlock = false
			code := strings.TrimSpace(currentBlock.String())
			if code != "" {
				explanation := strings.TrimSpace(blockContext)
				if explanation == "" {
					explanation = source
				}
				anti := isAntiPattern || fenceAntiPattern
				errType := ""
				if anti {
					errType = getErrorTypeFromContext(explanation)
					if errType == "" {
						errType = getErrorTypeFromContext(code)
					}
					if errType == "" {
						errType = "anti_pattern"
					}
				} else {
					errType = getErrorTypeFromContext(blockContext)
				}
				// Extract predicates from this code block
				predicates := extractPredicatesFromCode(code)
				for _, pred := range predicates {
					examples = append(examples, PredicateExample{
						PredicateName: pred,
						ExampleCode:   code,
						Explanation:   explanation,
						IsCorrect:     !anti,
						ErrorType:     errType,
						Source:        source,
					})
				}
			}
			fenceAntiPattern = false
			// Look ahead for context of next block
			for j := i + 1; j < len(lines) && j < i+5; j++ {
				nextLine := lines[j]
				if strings.HasPrefix(nextLine, "##") || strings.HasPrefix(nextLine, "###") {
					blockContext = strings.TrimSpace(strings.TrimLeft(nextLine, "#"))
					break
				}
			}
			continue
		}

		if inCodeBlock {
			currentBlock.WriteString(line)
			currentBlock.WriteString("\n")
		}
	}

	return examples
}

// extractPredicatesFromCode finds predicate names in Mangle code.
func extractPredicatesFromCode(code string) []string {
	predicatePattern := regexp.MustCompile(`([a-z_][a-z0-9_]*)\s*\(`)
	matches := predicatePattern.FindAllStringSubmatch(code, -1)

	seen := make(map[string]bool)
	var predicates []string

	// Skip common built-ins
	builtins := map[string]bool{
		"fn": true, "do": true, "let": true, "not": true,
		"true": true, "false": true,
	}

	for _, match := range matches {
		if len(match) > 1 {
			pred := match[1]
			if !builtins[pred] && !seen[pred] {
				seen[pred] = true
				predicates = append(predicates, pred)
			}
		}
	}

	return predicates
}

// getErrorTypeFromContext extracts error type from section context.
func getErrorTypeFromContext(context string) string {
	lower := strings.ToLower(context)
	switch {
	case strings.Contains(lower, "atom") && strings.Contains(lower, "string"):
		return "atom_string_confusion"
	case strings.Contains(lower, "aggregation"):
		return "aggregation_syntax"
	case strings.Contains(lower, "negation"):
		return "unsafe_negation"
	case strings.Contains(lower, "variable"):
		return "unbound_variable"
	case strings.Contains(lower, "type"):
		return "type_mismatch"
	case strings.Contains(lower, "syntax"):
		return "parse_error"
	default:
		return ""
	}
}

// mergePredicates merges EDB and IDB predicates, with EDB taking precedence.
func mergePredicates(edb, idb []PredicateEntry) []PredicateEntry {
	seen := make(map[string]bool)
	var result []PredicateEntry

	// Add all EDB predicates first
	for _, p := range edb {
		key := fmt.Sprintf("%s/%d", p.Name, p.Arity)
		if !seen[key] {
			seen[key] = true
			result = append(result, p)
		}
	}

	// Add IDB predicates that aren't already EDB
	for _, p := range idb {
		key := fmt.Sprintf("%s/%d", p.Name, p.Arity)
		if !seen[key] {
			seen[key] = true
			result = append(result, p)
		}
	}

	// Sort by name
	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})

	return result
}

// createErrorPatterns creates error patterns from known AI failure modes.
func createErrorPatterns() []ErrorPattern {
	return []ErrorPattern{
		{
			Name:             "undefined_predicate",
			ErrorRegex:       `undefined predicates?: \[([^\]]+)\]`,
			CauseDescription: "Rule uses predicates that are not declared in schemas.mg",
			FixTemplate:      "Replace undefined predicate with a declared one from the available predicates list, or check for typos in predicate names",
			Severity:         "silent_failure",
		},
		{
			Name:             "unbound_variable_negation",
			ErrorRegex:       `unbound variable .* in negation`,
			CauseDescription: "Variable in negated atom is not bound by a positive atom first",
			FixTemplate:      "Add a positive atom that binds the variable before the negation: bound(X), not other(X)",
			Severity:         "runtime_error",
		},
		{
			Name:             "atom_string_confusion",
			ErrorRegex:       `type mismatch|cannot unify`,
			CauseDescription: "Using \"string\" where /atom is expected or vice versa",
			FixTemplate:      "Use /atom for enum values, identifiers, status flags. Use \"string\" only for human-readable text",
			Severity:         "silent_failure",
		},
		{
			Name:             "missing_do_keyword",
			ErrorRegex:       `expected 'do' after|parse error.*group_by`,
			CauseDescription: "Aggregation pipeline missing 'do' keyword before fn:group_by",
			FixTemplate:      "Use: source() |> do fn:group_by(X), let N = fn:count()",
			Severity:         "parse_error",
		},
		{
			Name:             "wrong_aggregation_casing",
			ErrorRegex:       `(?i)unknown function fn:(count|sum|min|max|avg)`,
			CauseDescription: "Aggregation functions use lowercase: fn:count, fn:sum, fn:min, fn:max, fn:avg",
			FixTemplate:      "Use lowercase for aggregation functions: fn:count(), fn:sum(X), fn:min(X), fn:max(X), fn:avg(X)",
			Severity:         "runtime_error",
		},
		{
			Name:             "lowercase_variable",
			ErrorRegex:       `unexpected lowercase|invalid variable`,
			CauseDescription: "Variables must be UPPERCASE. Lowercase identifiers are atoms or predicates",
			FixTemplate:      "Change lowercase variables to UPPERCASE: x -> X, user -> User, result -> Result",
			Severity:         "parse_error",
		},
		{
			Name:             "missing_period",
			ErrorRegex:       `expected '\.'|unexpected end of rule`,
			CauseDescription: "Every Mangle rule and fact must end with a period (.)",
			FixTemplate:      "Add a period at the end of the rule: predicate(X) :- body(X).",
			Severity:         "parse_error",
		},
		{
			Name:             "wrong_decl_syntax",
			ErrorRegex:       `invalid declaration|\.decl`,
			CauseDescription: "Using Soufflé syntax (.decl) instead of Mangle syntax (Decl)",
			FixTemplate:      "Use Mangle Decl syntax: Decl predicate_name(Arg.Type<type>).",
			Severity:         "parse_error",
		},
		{
			Name:             "stratification_cycle",
			ErrorRegex:       `stratification|cyclic negation|recursive.*negation`,
			CauseDescription: "Rule has recursion through negation, creating unstable logic",
			FixTemplate:      "Break the cycle by introducing intermediate predicates without negation in the recursive path",
			Severity:         "runtime_error",
		},
		{
			Name:             "unsafe_head_variable",
			ErrorRegex:       `unsafe variable in head|unbound.*in head`,
			CauseDescription: "Variable in rule head is not bound by any atom in the body",
			FixTemplate:      "Ensure all head variables appear in at least one positive atom in the body",
			Severity:         "runtime_error",
		},
		{
			Name:             "wrong_negation_syntax",
			ErrorRegex:       `NOT|!.*expected`,
			CauseDescription: "Mangle uses 'not' (lowercase) for negation, not '!' or 'NOT'",
			FixTemplate:      "Use lowercase 'not': predicate(X) :- positive(X), not negative(X).",
			Severity:         "parse_error",
		},
		{
			Name:             "sql_style_aggregation",
			ErrorRegex:       `sum\(|count\(.*=`,
			CauseDescription: "Using SQL-style aggregation instead of Mangle pipeline syntax",
			FixTemplate:      "Use pipeline syntax: source(X) |> do fn:group_by(K), let Sum = fn:Sum(X).",
			Severity:         "parse_error",
		},
	}
}

// createDatabase creates the SQLite database with schema.
func createDatabase(path string) (*sql.DB, error) {
	dsn, err := sqlitepath.URI(path, "")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	store.ApplyDefaultPragmas(db, store.ProfileBulkBuild)

	// Create schema
	schema := `
		-- Core predicate definitions
		CREATE TABLE predicates (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			arity INTEGER NOT NULL,
			type TEXT NOT NULL,              -- 'EDB' | 'IDB'
			category TEXT NOT NULL,          -- 'core', 'shard', 'campaign', 'safety', 'tool', etc.
			description TEXT,
			safety_level TEXT,               -- 'safe', 'requires_binding', 'negation_sensitive', 'stratification_critical'
			domain TEXT,                     -- For JIT selection
			section TEXT,
			source_file TEXT,
			activation_priority INTEGER DEFAULT 50,   -- Priority for ActivationEngine (0-100, higher = more important)
			serialization_order INTEGER DEFAULT 100,  -- Order for FactSerializer (1=first)
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(name, arity)
		);
		CREATE INDEX idx_predicates_name ON predicates(name);
		CREATE INDEX idx_predicates_domain ON predicates(domain);
		CREATE INDEX idx_predicates_category ON predicates(category);
		CREATE INDEX idx_predicates_type ON predicates(type);
		CREATE INDEX idx_predicates_priority ON predicates(activation_priority DESC);
		CREATE INDEX idx_predicates_serialization ON predicates(serialization_order);

		-- Argument type specifications
		CREATE TABLE predicate_args (
			predicate_id INTEGER REFERENCES predicates(id),
			arg_position INTEGER NOT NULL,
			arg_name TEXT,
			arg_type TEXT NOT NULL,          -- 'atom', 'string', 'number', 'list', 'map', 'any'
			is_bound_required BOOLEAN DEFAULT FALSE,
			PRIMARY KEY (predicate_id, arg_position)
		);

		-- Domain groupings for JIT context selection
		CREATE TABLE predicate_domains (
			predicate_id INTEGER REFERENCES predicates(id),
			domain TEXT NOT NULL,
			relevance_score REAL DEFAULT 1.0,
			PRIMARY KEY (predicate_id, domain)
		);
		CREATE INDEX idx_predicate_domains_domain ON predicate_domains(domain);

		-- Common error patterns (for repair guidance)
		CREATE TABLE error_patterns (
			id INTEGER PRIMARY KEY,
			pattern_name TEXT NOT NULL UNIQUE,
			error_regex TEXT,                -- Regex to match error messages
			cause_description TEXT,
			fix_template TEXT,               -- Template for fix guidance
			severity TEXT                    -- 'silent_failure', 'parse_error', 'runtime_error'
		);

		-- Example usage patterns from skill resources
		CREATE TABLE predicate_examples (
			id INTEGER PRIMARY KEY,
			predicate_name TEXT NOT NULL,
			example_code TEXT NOT NULL,
			explanation TEXT,
			is_correct BOOLEAN NOT NULL,     -- TRUE = good example, FALSE = anti-pattern
			error_type TEXT,                 -- For anti-patterns: what error this causes
			source TEXT NOT NULL
		);
		CREATE INDEX idx_examples_predicate ON predicate_examples(predicate_name);
		CREATE INDEX idx_examples_correct ON predicate_examples(is_correct);

		-- Quick lookup view for predicate signatures
		CREATE VIEW predicate_signatures AS
		SELECT
			p.id,
			p.name,
			p.arity,
			p.type,
			p.category,
			p.domain,
			p.safety_level,
			GROUP_CONCAT(pa.arg_name || ':' || pa.arg_type, ', ') as signature
		FROM predicates p
		LEFT JOIN predicate_args pa ON p.id = pa.predicate_id
		GROUP BY p.id
		ORDER BY p.name;
	`

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create schema: %w", err)
	}

	fmt.Println("      Staged database schema created")
	return db, nil
}

// populateDatabase inserts all predicates, error patterns, and examples.
func populateDatabase(db *sql.DB, predicates []PredicateEntry, errorPatterns []ErrorPattern, examples []PredicateExample) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Batch processing for predicates
	batchSize := 500

	for i := 0; i < len(predicates); i += batchSize {
		end := i + batchSize
		if end > len(predicates) {
			end = len(predicates)
		}

		batch := predicates[i:end]

		var valueStrings []string
		var valueArgs []interface{}

		for _, p := range batch {
			desc := strings.TrimSpace(p.Description)
			if desc == "" {
				if p.Section != "" && p.Section != "unknown" {
					desc = fmt.Sprintf("%s/%d (%s predicate in %s, section %s)", p.Name, p.Arity, p.Type, p.SourceFile, p.Section)
				} else {
					desc = fmt.Sprintf("%s/%d (%s %s predicate in %s)", p.Name, p.Arity, p.Category, p.Type, p.SourceFile)
				}
			}
			valueStrings = append(valueStrings, "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
			valueArgs = append(valueArgs, p.Name, p.Arity, p.Type, p.Category, desc, p.SafetyLevel, p.Domain, p.Section, p.SourceFile, p.ActivationPriority, p.SerializationOrder)
		}

		stmt := fmt.Sprintf(`
			INSERT INTO predicates (name, arity, type, category, description, safety_level, domain, section, source_file, activation_priority, serialization_order)
			VALUES %s RETURNING id, name, arity
		`, strings.Join(valueStrings, ","))

		rows, err := tx.Query(stmt, valueArgs...)
		if err != nil {
			return fmt.Errorf("failed to insert batch of predicates: %w", err)
		}

		predIDs := make(map[ast.PredicateSym]int64, len(batch))
		for rows.Next() {
			var id int64
			var key ast.PredicateSym
			if err := rows.Scan(&id, &key.Symbol, &key.Arity); err != nil {
				rows.Close()
				return fmt.Errorf("failed to get predicate ID: %w", err)
			}
			predIDs[key] = id
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read inserted predicate IDs: %w", err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(predIDs) != len(batch) {
			return fmt.Errorf("inserted %d predicates for a batch of %d", len(predIDs), len(batch))
		}

		// Batch args and domains
		var argValueStrings []string
		var argValueArgs []interface{}
		var domainValueStrings []string
		var domainValueArgs []interface{}

		for _, p := range batch {
			predID, ok := predIDs[ast.PredicateSym{Symbol: p.Name, Arity: p.Arity}]
			if !ok {
				return fmt.Errorf("inserted batch omitted %s/%d", p.Name, p.Arity)
			}

			for _, arg := range p.ArgumentDefs {
				argValueStrings = append(argValueStrings, "(?, ?, ?, ?, ?)")
				argValueArgs = append(argValueArgs, predID, arg.Position, arg.Name, arg.Type, arg.IsBoundRequired)
			}

			domainValueStrings = append(domainValueStrings, "(?, ?, ?)")
			domainValueArgs = append(domainValueArgs, predID, p.Domain, 1.0)
		}

		if len(argValueStrings) > 0 {
			argStmt := fmt.Sprintf(`
				INSERT INTO predicate_args (predicate_id, arg_position, arg_name, arg_type, is_bound_required)
				VALUES %s
			`, strings.Join(argValueStrings, ","))
			if _, err := tx.Exec(argStmt, argValueArgs...); err != nil {
				return fmt.Errorf("failed to insert batch of args: %w", err)
			}
		}

		if len(domainValueStrings) > 0 {
			domainStmt := fmt.Sprintf(`
				INSERT INTO predicate_domains (predicate_id, domain, relevance_score)
				VALUES %s
			`, strings.Join(domainValueStrings, ","))
			if _, err := tx.Exec(domainStmt, domainValueArgs...); err != nil {
				return fmt.Errorf("failed to insert batch of domains: %w", err)
			}
		}
	}

	// Insert error patterns
	if len(errorPatterns) > 0 {
		var epValueStrings []string
		var epValueArgs []interface{}
		for _, ep := range errorPatterns {
			epValueStrings = append(epValueStrings, "(?, ?, ?, ?, ?)")
			epValueArgs = append(epValueArgs, ep.Name, ep.ErrorRegex, ep.CauseDescription, ep.FixTemplate, ep.Severity)
		}
		epStmt := fmt.Sprintf(`
			INSERT INTO error_patterns (pattern_name, error_regex, cause_description, fix_template, severity)
			VALUES %s
		`, strings.Join(epValueStrings, ","))
		if _, err := tx.Exec(epStmt, epValueArgs...); err != nil {
			return fmt.Errorf("failed to insert error patterns: %w", err)
		}
	}

	// Insert predicate examples
	if len(examples) > 0 {
		var exValueStrings []string
		var exValueArgs []interface{}
		for _, ex := range examples {
			exValueStrings = append(exValueStrings, "(?, ?, ?, ?, ?, ?)")
			exValueArgs = append(exValueArgs, ex.PredicateName, ex.ExampleCode, ex.Explanation, ex.IsCorrect, ex.ErrorType, ex.Source)
		}
		exStmt := fmt.Sprintf(`
			INSERT INTO predicate_examples (predicate_name, example_code, explanation, is_correct, error_type, source)
			VALUES %s
		`, strings.Join(exValueStrings, ","))
		if _, err := tx.Exec(exStmt, exValueArgs...); err != nil {
			return fmt.Errorf("failed to insert examples: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	fmt.Printf("      Inserted %d predicates, %d error patterns, and %d examples\n", len(predicates), len(errorPatterns), len(examples))
	return nil
}

// printSummary prints statistics about the generated database.
func printSummary(db *sql.DB) {
	fmt.Println()
	fmt.Println("--- Summary ---")

	// Total predicates
	var total int
	if err := db.QueryRow("SELECT COUNT(*) FROM predicates").Scan(&total); err == nil {
		fmt.Printf("  Total predicates: %d\n", total)
	}

	// By type
	fmt.Println("  By type:")
	rows, err := db.Query(`SELECT type, COUNT(*) FROM predicates GROUP BY type ORDER BY type`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var t string
			var cnt int
			if err := rows.Scan(&t, &cnt); err == nil {
				fmt.Printf("    %-15s %d\n", t, cnt)
			}
		}
	}

	// By domain
	fmt.Println("  By domain:")
	rows, err = db.Query(`SELECT domain, COUNT(*) as cnt FROM predicates GROUP BY domain ORDER BY cnt DESC LIMIT 10`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var domain string
			var cnt int
			if err := rows.Scan(&domain, &cnt); err == nil {
				fmt.Printf("    %-20s %d\n", domain, cnt)
			}
		}
	}

	// By category
	fmt.Println("  By category:")
	rows, err = db.Query(`SELECT category, COUNT(*) as cnt FROM predicates GROUP BY category ORDER BY cnt DESC LIMIT 10`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var category string
			var cnt int
			if err := rows.Scan(&category, &cnt); err == nil {
				fmt.Printf("    %-20s %d\n", category, cnt)
			}
		}
	}

	// Error patterns
	var errorCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM error_patterns").Scan(&errorCount); err == nil {
		fmt.Printf("  Error patterns: %d\n", errorCount)
	}

	// Predicate examples
	var exampleCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM predicate_examples").Scan(&exampleCount); err == nil {
		fmt.Printf("  Predicate examples: %d\n", exampleCount)
	}

	// Example breakdown
	var correctCount, antiPatternCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM predicate_examples WHERE is_correct = 1").Scan(&correctCount); err == nil {
		fmt.Printf("    Correct examples: %d\n", correctCount)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM predicate_examples WHERE is_correct = 0").Scan(&antiPatternCount); err == nil {
		fmt.Printf("    Anti-patterns: %d\n", antiPatternCount)
	}

	// Priority distribution
	fmt.Println("  By activation priority:")
	rows, err = db.Query(`SELECT
		CASE
			WHEN activation_priority >= 90 THEN 'High (90-100)'
			WHEN activation_priority >= 70 THEN 'Medium (70-89)'
			WHEN activation_priority >= 50 THEN 'Default (50-69)'
			ELSE 'Low (0-49)'
		END as priority_band,
		COUNT(*) as cnt
		FROM predicates
		GROUP BY priority_band
		ORDER BY MIN(activation_priority) DESC`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var band string
			var cnt int
			if err := rows.Scan(&band, &cnt); err == nil {
				fmt.Printf("    %-20s %d\n", band, cnt)
			}
		}
	}

}
