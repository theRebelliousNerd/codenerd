package mangle

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/builtin"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/symbols"
	"golang.org/x/sync/singleflight"
)

// schemaDeclCache holds the schemas-derived portion of a validator inventory,
// keyed by the schemas text itself (constitution, extensions, orientation
// decls). That text is identical across the kernels booting one workspace,
// while learnedText varies per heal pass, so caching the scan turns the
// per-boot double LoadDeclaredPredicates (early heal build and final refresh,
// times every parallel kernel) into one scan. The key is the full text, never
// a hash of it: two constitutions that collided would share an inventory and
// slip schema-drift validation. A process sees few distinct constitutions;
// the cap only bounds a pathological one.
var schemaDeclCache = struct {
	sync.Mutex
	entries map[string]schemaDeclCacheEntry
}{entries: make(map[string]schemaDeclCacheEntry)}

const schemaDeclCacheMax = 16

// A cold native parse is expensive and the parser already serializes its
// work. Coalesce only in-flight misses for identical full schema text.
var schemaDeclFlight singleflight.Group

type schemaDeclCacheEntry struct {
	preds     map[string]bool
	arities   map[string]int
	qualified map[string][]int
}

// cachedSchemaDecls returns a read-only inventory scanned from schemasText.
func cachedSchemaDecls(schemasText string) (schemaDeclCacheEntry, bool) {
	schemaDeclCache.Lock()
	e, ok := schemaDeclCache.entries[schemasText]
	schemaDeclCache.Unlock()
	return e, ok
}

// storeSchemaDecls takes ownership of an immutable, schema-only inventory.
func storeSchemaDecls(schemasText string, preds map[string]bool, arities map[string]int, qualified map[string][]int) {
	schemaDeclCache.Lock()
	defer schemaDeclCache.Unlock()
	if _, exists := schemaDeclCache.entries[schemasText]; exists {
		return
	}
	if len(schemaDeclCache.entries) >= schemaDeclCacheMax {
		clear(schemaDeclCache.entries)
	}
	schemaDeclCache.entries[schemasText] = schemaDeclCacheEntry{preds: preds, arities: arities, qualified: qualified}
}

func loadSchemaDecls(text string) (schemaDeclCacheEntry, error) {
	if cached, ok := cachedSchemaDecls(text); ok {
		return cached, nil
	}
	value, err, _ := schemaDeclFlight.Do(text, func() (any, error) {
		if cached, ok := cachedSchemaDecls(text); ok {
			return cached, nil
		}
		// Parse into a private inventory so a requesting validator's learned
		// heads or manually supplied arities cannot enter the process cache.
		inventory := NewSchemaValidator(text, "")
		if err := inventory.extractSchemaDecls(text); err != nil {
			return nil, err
		}
		storeSchemaDecls(text, inventory.declaredPredicates, inventory.predicateArities, inventory.qualifiedArities)
		return schemaDeclCacheEntry{inventory.declaredPredicates, inventory.predicateArities, inventory.qualifiedArities}, nil
	})
	if err != nil {
		return schemaDeclCacheEntry{}, err
	}
	return value.(schemaDeclCacheEntry), nil
}

// =============================================================================
// SCHEMA VALIDATOR (Bug #18 Fix - Schema Drift Prevention)
// =============================================================================
// Prevents the agent from hallucinating predicates in learned rules that have
// no data source. All predicates used in rule bodies MUST be declared in
// schemas.mg or already exist in learned.mg.
//
// Example BAD rule (will be rejected):
//   candidate_action(/monitor_server) :- server_health(/degraded).
//   ^ "server_health" is not declared - this rule will never fire!
//
// This enforces the constraint: ∀ predicate P in rule body: P ∈ DeclaredSchema

// SchemaValidator validates that rules only use declared predicates.
type SchemaValidator struct {
	declaredPredicates map[string]bool
	predicateArities   map[string]int   // Last declaration for the name-only arity API.
	qualifiedArities   map[string][]int // All declared arities; immutable after inventory construction.
	schemasText        string
	learnedText        string
}

// LearnedHeadProtection is what a learned rule may not define beyond
// forbiddenLearnedHeads, as the program it would join sees it: the grant path
// derived from that program's rules, and the predicates only the host may
// produce. It is passed per validation rather than stored, because the
// program changes (AppendPolicy, LoadPolicyFile, ...) under a validator that
// clones share.
type LearnedHeadProtection struct {
	// GrantPath is the program's grant path (GrantPathOfSource).
	GrantPath GrantPath
	// GrantPathErr is set when the grant path could not be derived. Then no
	// learned rule is admitted: none can be shown not to widen a grant.
	GrantPathErr error
	// HostOnly maps a host witness or conclusion to why a model may not
	// define it (the control-packet gate refuses the same set).
	HostOnly map[string]string
}

// protectedHead returns why a learned rule may not define head, or nil.
func (p LearnedHeadProtection) protectedHead(head string) error {
	if reason, forbidden := forbiddenLearnedHeads[head]; forbidden {
		return fmt.Errorf("learned rule defines protected predicate %q: %s", head, reason)
	}
	if via, ok := p.GrantPath.Contains(head); ok {
		return fmt.Errorf("learned rule defines protected predicate %q: its facts can widen the constitutional grant (it reaches permitted through %s); a learned rule may narrow a grant, never widen one", head, via)
	}
	if reason, ok := p.HostOnly[head]; ok {
		return fmt.Errorf("learned rule defines protected predicate %q: %s", head, reason)
	}
	return nil
}

// checkLearnedHeads checks the lexical head first and then every parsed
// clause. The lexical witness still protects incomplete or malformed source.
func checkLearnedHeads(head string, clauses []ast.Clause, protection LearnedHeadProtection) error {
	if head != "" {
		if err := protection.protectedHead(head); err != nil {
			return err
		}
	}
	for _, clause := range clauses {
		if err := protection.protectedHead(clause.Head.Predicate.Symbol); err != nil {
			return err
		}
	}
	return nil
}

// NewSchemaValidator creates a validator with the system schemas.
func NewSchemaValidator(schemasText, learnedText string) *SchemaValidator {
	return &SchemaValidator{
		declaredPredicates: make(map[string]bool),
		predicateArities:   make(map[string]int),
		schemasText:        schemasText,
		learnedText:        learnedText,
	}
}

// LoadDeclaredPredicates parses schemas.mg and extracts all Decl statements.
// The schemas-derived scan is cached process-wide: every kernel booting the same
// workspace shares one inventory over the constitution. Learned heads are
// still scanned per validator so healing stays exact.
func (sv *SchemaValidator) LoadDeclaredPredicates() error {
	if sv.schemasText != "" {
		inventory, err := loadSchemaDecls(sv.schemasText)
		if err != nil {
			return fmt.Errorf("failed to parse schemas: %w", err)
		}
		for predicate := range inventory.preds {
			sv.declaredPredicates[predicate] = true
		}
		for predicate, arity := range inventory.arities {
			sv.predicateArities[predicate] = arity
		}
		sv.qualifiedArities = inventory.qualified
	}

	// Also extract any predicates defined as heads in learned.mg
	if sv.learnedText != "" {
		if err := sv.extractHeadPredicatesFromText(sv.learnedText); err != nil {
			return fmt.Errorf("failed to parse learned rules: %w", err)
		}
	}

	return nil
}

// extractDeclsFromText parses text and extracts all predicates from Decl statements.
func (sv *SchemaValidator) extractDeclsFromText(text string) error {
	// The head pattern locates `Decl name(`; the argument list is then
	// scanned to its matching close paren, because a `[^)]*` capture
	// truncates nested terms (Decl foo(bar(1,2), X) would lose everything
	// after the first `)`).
	matches := declHeadPattern.FindAllStringSubmatchIndex(text, -1)

	for _, m := range matches {
		if len(m) < 4 || m[2] < 0 {
			continue
		}
		predicate := text[m[2]:m[3]]
		argsStr := balancedArgs(text, m[1])
		if argsStr == "" && !(m[1] < len(text) && text[m[1]] == ')') {
			return fmt.Errorf("unbalanced parentheses in Decl %s", predicate)
		}
		sv.declaredPredicates[predicate] = true
		sv.predicateArities[predicate] = countTopLevelArgs(argsStr)
	}

	return nil
}

// extractSchemaDecls inventories explicit declarations on valid source. Old
// fragments without complete statements still use the lexical inventory.
func (sv *SchemaValidator) extractSchemaDecls(text string) error {
	unit, err := ParseUnit(strings.NewReader(text))
	if err != nil {
		return sv.extractDeclsFromText(text)
	}
	qualified := make(map[string][]int)
	for _, decl := range unit.Decls {
		predicate := decl.DeclaredAtom.Predicate
		if predicate == symbols.Package || predicate == symbols.Use || decl.IsSynthetic() {
			continue
		}
		name := predicate.Symbol
		sv.declaredPredicates[name] = true
		sv.predicateArities[name] = predicate.Arity
		if strings.Contains(name, ".") && !slices.Contains(qualified[name], predicate.Arity) {
			qualified[name] = append(qualified[name], predicate.Arity)
		}
	}
	for _, values := range qualified {
		sort.Ints(values)
	}
	sv.qualifiedArities = qualified
	return nil
}

// balancedArgs returns the argument list starting at the open paren that
// ends at fromIdx (the index just past it), scanned to its match.
func balancedArgs(text string, fromIdx int) string {
	depth := 1
	for i := fromIdx; i < len(text); i++ {
		if text[i] == '(' {
			depth++
		} else if text[i] == ')' {
			depth--
			if depth == 0 {
				return text[fromIdx:i]
			}
		}
	}
	return ""
}

// extractHeadPredicatesFromText extracts predicates that are defined as rule heads.
// These are implicitly declared by being derived.
func (sv *SchemaValidator) extractHeadPredicatesFromText(text string) error {
	// Pattern: predicate(args) :- ...
	// or: predicate(args).
	matches := headPattern.FindAllStringSubmatch(text, -1)

	for _, match := range matches {
		if len(match) > 1 {
			predicate := match[1]
			sv.declaredPredicates[predicate] = true
		}
	}

	return nil
}

// learnedAtomValidator checks the syntax of model-authored rule heads.
// It is shared and read-only: ValidateAtom never mutates the maps, so
// concurrent validation is safe. Do not call UpdateFromProgramInfo on it.
var learnedAtomValidator = NewAtomValidator()

// ValidateRule checks if a rule only uses declared predicates in its body.
// Returns error if any undefined predicate is found.
func (sv *SchemaValidator) ValidateRule(ruleText string) error {
	body, isRule := splitRuleBody(ruleText)
	if !isRule {
		// Fact, not a rule - no body to validate
		return nil
	}

	source := strings.TrimSpace(ruleText)
	if !strings.HasSuffix(source, ".") {
		source += "."
	}
	unit, err := ParseUnit(strings.NewReader(source))
	return sv.validateRuleBody(body, unit, err)
}

func (sv *SchemaValidator) validateRuleBody(body string, unit parse.SourceUnit, parseErr error) error {
	var undefined []string
	if parseErr == nil {
		for _, clause := range unit.Clauses {
			for _, premise := range clause.Premises {
				for _, predicate := range premisePredicates(premise) {
					name := predicate.Symbol
					if _, known := builtin.Predicates[predicate]; known || sv.isBuiltin(name) {
						continue
					}
					if !sv.declaredPredicates[name] {
						undefined = append(undefined, name)
						continue
					}
					// The qualified inventory uses the full lexical name.
					// Keep ordinary premise arity checks in program analysis.
					arities := sv.qualifiedArities[name]
					if len(arities) > 0 && !slices.Contains(arities, predicate.Arity) {
						if len(arities) == 1 {
							return fmt.Errorf("arity mismatch: %s has %d args but schema declares %d", name, predicate.Arity, arities[0])
						}
						return fmt.Errorf("arity mismatch: %s has %d args but schema declares arities %v", name, predicate.Arity, arities)
					}
				}
			}
		}
	} else {
		// Preserve the legacy diagnostics for incomplete or malformed
		// source. Syntax admission remains the caller's responsibility.
		for _, match := range predicatePattern.FindAllStringSubmatch(body, -1) {
			predicate := match[1]
			if !sv.isBuiltin(predicate) && !sv.declaredPredicates[predicate] {
				undefined = append(undefined, predicate)
			}
		}
	}

	if len(undefined) > 0 {
		return fmt.Errorf("rule uses undefined predicates: %v (available: %v)",
			undefined, sv.getAvailablePredicates())
	}

	return nil
}

// ValidateLearnedRule validates a learned rule/fact against the static
// protected heads only. A caller that knows the program the rule would join --
// the kernel always does -- must use ValidateLearnedRuleProtected, which also
// refuses the program's grant path and the host's witnesses.
func (sv *SchemaValidator) ValidateLearnedRule(ruleText string) error {
	return sv.ValidateLearnedRuleProtected(ruleText, LearnedHeadProtection{})
}

// ValidateLearnedRuleProtected validates a learned rule/fact.
//
// In addition to schema drift checks (undefined predicates in the body), learned rules are
// prevented from defining protected control-plane predicates that must remain deterministic:
// forbiddenLearnedHeads, and p's grant path and host-only heads, for every statement in
// ruleText. Also validates that head predicates match declared arities and that learned
// facts only assert into declared predicates (schema drift prevention).
func (sv *SchemaValidator) ValidateLearnedRuleProtected(ruleText string, p LearnedHeadProtection) error {
	return sv.validateLearnedRule(strings.TrimSpace(ruleText), p, nil)
}

func (sv *SchemaValidator) validateLearnedRule(source string, p LearnedHeadProtection, parsed *parse.SourceUnit) error {
	trimmed := source
	// The lexer ends a hash comment at a newline. Skip only leading
	// comment lines so hashes inside the statement remain literal.
	for strings.HasPrefix(trimmed, "#") {
		_, rest, _ := strings.Cut(trimmed, "\n")
		trimmed = strings.TrimSpace(rest)
	}
	if trimmed == "" {
		return nil
	}

	head := sv.extractHeadPredicate(trimmed)
	body, isRule := splitRuleBody(trimmed)

	var unit parse.SourceUnit
	var parseErr error
	if parsed != nil && trimmed == source {
		unit = *parsed
	} else {
		unit, parseErr = ParseUnit(strings.NewReader(trimmed))
	}
	var clauses []ast.Clause
	if parseErr == nil {
		clauses = unit.Clauses
	}
	if err := checkLearnedHeads(head, clauses, p); err != nil {
		return err
	}
	if p.GrantPathErr != nil {
		return fmt.Errorf("learned rule not admitted: %w", p.GrantPathErr)
	}

	// Atom-syntax check on whatever the model put in head position. This
	// runs even when the head regex could not name a predicate (uppercase
	// head, missing parens): a regex miss must not excuse the text from
	// validation. Unknown predicates are warnings, not errors - learning
	// new predicates is legitimate - so only Error/Fatal severities block.
	// Forbidden heads report as forbidden above, never as malformed here.
	if ht := headText(trimmed); ht != "" {
		if verdict := learnedAtomValidator.ValidateAtom(ht); !verdict.Valid {
			return fmt.Errorf("learned rule head failed atom validation: %s", firstFatalOrError(verdict))
		}
	}

	if head != "" {

		// Schema drift check for learned FACTS only (not rules).
		// A learned fact like undeclared_pred("oops"). asserts data for a predicate with no Decl —
		// it will never be consumed by any rule. But a learned rule like
		// candidate_action(/x) :- user_intent(...) legitimately derives a new predicate.
		if !isRule && !sv.declaredPredicates[head] && !sv.isBuiltin(head) {
			return fmt.Errorf("undeclared predicate %q in learned fact (available: %v)", head, sv.getAvailablePredicates())
		}

		// Validate arity of head predicate against declared schema
		if err := sv.validateHeadArity(trimmed, head); err != nil {
			return err
		}
	}

	if !isRule {
		return nil
	}
	// Premise validation has historically accepted a missing terminator.
	// Preserve that view of the source without using it for head protection.
	if !strings.HasSuffix(trimmed, ".") {
		unit, parseErr = ParseUnit(strings.NewReader(trimmed + "."))
	}
	return sv.validateRuleBody(body, unit, parseErr)
}

// HotLoadRule validates a single rule via syntax parsing and schema checks.
// This mirrors the RuleValidator contract used by the feedback loop.
func (sv *SchemaValidator) HotLoadRule(rule string) error {
	trimmed := strings.TrimSpace(rule)
	if trimmed == "" {
		return fmt.Errorf("empty rule")
	}
	if !strings.HasSuffix(trimmed, ".") {
		trimmed += "."
	}
	unit, err := ParseUnit(strings.NewReader(trimmed))
	if err != nil {
		return fmt.Errorf("parse error: %w", err)
	}
	return sv.validateLearnedRule(trimmed, LearnedHeadProtection{}, &unit)
}

// validateHeadArity checks that the head predicate's argument count matches the schema.
func (sv *SchemaValidator) validateHeadArity(line, headName string) error {
	expectedArity, hasDeclaredArity := sv.predicateArities[headName]
	if !hasDeclaredArity {
		// Not declared, skip arity check (schema validation will catch undefined)
		return nil
	}

	// Extract actual arity from the line: predicate_name(arg1, arg2, ...)
	// Find the opening paren after the predicate name
	_, after, ok := strings.Cut(line, headName)
	if !ok {
		return nil
	}

	// Find the argument list
	afterHead := after
	parenStart := strings.Index(afterHead, "(")
	if parenStart < 0 {
		return nil
	}

	// Find matching close paren (handle nested parens)
	depth := 0
	argStart := parenStart + 1
	argEnd := -1
	for i, c := range afterHead[parenStart:] {
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				argEnd = parenStart + i
				break
			}
		}
	}

	if argEnd < 0 {
		return nil // Malformed, let parse handle it
	}

	argsStr := strings.TrimSpace(afterHead[argStart:argEnd])
	actualArity := countTopLevelArgs(argsStr)

	if actualArity != expectedArity {
		return fmt.Errorf("arity mismatch: %s has %d args but schema declares %d",
			headName, actualArity, expectedArity)
	}

	return nil
}

// countTopLevelArgs counts comma-separated arguments at paren depth 0,
// ignoring commas inside double-quoted strings. A naive comma count breaks
// on nested terms (foo(bar(1,2), X) has two args, not three) and on string
// contents (foo("a,b", X) has two args, not three).
func countTopLevelArgs(argsStr string) int {
	argsStr = strings.TrimSpace(argsStr)
	if argsStr == "" {
		return 0
	}
	depth, count, inQuote := 0, 1, false
	for _, c := range argsStr {
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				count++
			}
		}
	}
	return count
}

var forbiddenLearnedHeads = map[string]string{
	// Constitutional gate is core-owned; learned rules must not grant permissions.
	"permitted":              "constitutional permission is core-owned (do not learn permissions)",
	"safe_action":            "constitutional allowlist is core-owned (do not extend via learned rules)",
	"human_approval_granted": "human approvals are host-asserted for one exact request, never learned",
	"human_approvable":       "which actions a person may approve is core policy, not learned",

	// Runtime pipeline facts are produced by system shards; learned rules must not spoof them.
	"pending_action":          "produced by executive_policy shard",
	"permitted_action":        "produced by constitution_gate shard",
	"permission_check_result": "produced by constitution_gate shard",
	"routing_result":          "produced by tactile_router shard",
	"execution_result":        "produced by virtual_store",
	"system_shard_state":      "produced by system shard supervisor",
}

var declHeadPattern = regexp.MustCompile(`(?m)^Decl\s+([a-z_][a-z0-9_]*)\s*\(`)

var headPattern = regexp.MustCompile(`(?m)^([a-z_][a-z0-9_]*)\s*\(`)

var predicatePattern = regexp.MustCompile(`([a-z_][a-z0-9_]*)\s*\(`)

var learnedHeadPattern = regexp.MustCompile(`^([a-z_][a-z0-9_]*)\s*\(`)

func (sv *SchemaValidator) extractHeadPredicate(line string) string {
	match := learnedHeadPattern.FindStringSubmatch(line)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

// splitRuleBody splits a rule into head and body at the first :- outside
// string literals. A naive strings.Split misfires when ":-" appears inside
// a quoted atom argument, validating a fragment of the head as the body.
func splitRuleBody(ruleText string) (body string, isRule bool) {
	inString, escaped := false, false
	for i := 0; i+1 < len(ruleText); i++ {
		c := ruleText[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == ':' && ruleText[i+1] == '-' {
			return ruleText[i+2:], true
		}
	}
	return "", false
}

// headText returns the head of a rule (or the whole fact) for atom
// validation: everything before the rule separator, outside strings.
func headText(ruleText string) string {
	inString, escaped := false, false
	for i := 0; i+1 < len(ruleText); i++ {
		c := ruleText[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == ':' && ruleText[i+1] == '-' {
			return strings.TrimSpace(ruleText[:i])
		}
	}
	return strings.TrimSpace(ruleText)
}

// firstFatalOrError renders the first blocking diagnostic in a verdict.
func firstFatalOrError(v ValidationResult) string {
	for _, e := range v.Errors {
		if e.Severity >= SeverityError {
			return e.Message
		}
	}
	return "invalid atom"
}

// ValidateRules validates multiple rules at once.
func (sv *SchemaValidator) ValidateRules(rules []string) []error {
	var errors []error
	if len(rules) > 0 {
		errors = make([]error, 0, len(rules))
	}
	for i, rule := range rules {
		if err := sv.ValidateRule(rule); err != nil {
			errors = append(errors, fmt.Errorf("rule %d: %w", i+1, err))
		}
	}
	if len(errors) == 0 {
		return nil
	}
	return errors
}

// ValidateProgram validates an entire Mangle program text.
//
// The analysis result used to be computed and then thrown away — `_ = programInfo`
// under the comment "Suppress 'programInfo declared but not used' error by using
// it" — while the actual check was strings.Split(programText, "\n") plus a
// substring test for ":-". That stand-in was blind in both directions. A rule
// wrapped across lines (which is every non-trivial rule in defaults/) had only
// its FIRST fragment validated: continuation lines carry no ":-" so they were
// skipped entirely, and the fragment's truncated body hid every predicate below
// the wrap. In the other direction, a ":-" inside a string literal or a trailing
// comment was validated as though it were a rule. A nil return from whole-program
// validation therefore meant close to nothing.
//
// The parser has already produced the clauses; use them. Premise predicates now
// come from the desugared AST, which has resolved wrapping, negation, string
// literals and comments before we look at a single name.
//
// Scope, so callers know what a nil return buys: this checks that every body
// predicate has a data source (Bug #18, schema drift). Syntax errors come from
// ParseUnit and binding/stratification errors from AnalyzeOneUnit; both are
// returned verbatim above.
func (sv *SchemaValidator) ValidateProgram(programText string) error {
	parsed, err := ParseUnit(strings.NewReader(programText))
	if err != nil {
		return fmt.Errorf("parse error: %w", err)
	}

	programInfo, err := analysis.AnalyzeOneUnit(parsed, nil)
	if err != nil {
		return fmt.Errorf("analysis error: %w", err)
	}

	// A body predicate is sourced if the system schema declares it, if Mangle
	// builds it in, or if THIS program produces it (rule head or standalone
	// fact). Anything else is drift: analysis accepts the rule because the
	// program declared the predicate locally, and the rule then never fires
	// because nothing in the running system ever asserts it.
	produced := make(map[string]bool, len(programInfo.Rules)+len(programInfo.InitialFacts))
	for _, rule := range programInfo.Rules {
		produced[rule.Head.Predicate.Symbol] = true
	}
	for _, fact := range programInfo.InitialFacts {
		produced[fact.Predicate.Symbol] = true
	}

	var errors []string
	for _, rule := range programInfo.Rules {
		for _, name := range sv.unsourcedPremisePredicates(rule, produced) {
			errors = append(errors, fmt.Sprintf("rule %s uses undefined predicate %q (available: %v)",
				rule.Head.Predicate.Symbol, name, sv.getAvailablePredicates()))
		}
	}

	if len(errors) > 0 {
		return fmt.Errorf("validation errors:\n%s", strings.Join(errors, "\n"))
	}

	return nil
}

// unsourcedPremisePredicates returns the body predicates of one clause that no
// schema declares, no builtin provides, and this program does not produce.
// Reported in premise order, once per name per clause.
func (sv *SchemaValidator) unsourcedPremisePredicates(rule ast.Clause, produced map[string]bool) []string {
	var undefined []string
	seen := make(map[string]bool)

	for _, premise := range rule.Premises {
		for _, sym := range premisePredicates(premise) {
			name := sym.Symbol
			if seen[name] {
				continue
			}
			// Builtins (:lt, :match_prefix, ...) and the synthetic predicates
			// analysis generates while desugaring transforms have no Decl and
			// are not drift.
			if sym.IsBuiltin() || sym.IsInternalPredicate() || sv.isBuiltin(name) {
				continue
			}
			if sv.declaredPredicates[name] || produced[name] {
				continue
			}
			seen[name] = true
			undefined = append(undefined, name)
		}
	}

	return undefined
}

// premisePredicates returns the predicate symbols a single premise references.
// Eq, Ineq and transform statements carry no predicate and yield nothing.
func premisePredicates(term ast.Term) []ast.PredicateSym {
	switch t := term.(type) {
	case ast.Atom:
		return []ast.PredicateSym{t.Predicate}
	case ast.NegAtom:
		return []ast.PredicateSym{t.Atom.Predicate}
	case ast.TemporalAtom:
		return []ast.PredicateSym{t.Atom.Predicate}
	case ast.TemporalLiteral:
		return premisePredicates(t.Literal)
	}
	return nil
}

// mangleBuiltins is the set of built-in Mangle operators (package-level to avoid per-call allocation).
var mangleBuiltins = map[string]bool{
	"count":   true,
	"sum":     true,
	"min":     true,
	"max":     true,
	"avg":     true,
	"bound":   true,
	"applyFn": true,
	"fn":      true,
	"match":   true,
	"collect": true,
}

// isBuiltin checks if a predicate is a built-in Mangle operator.
func (sv *SchemaValidator) isBuiltin(predicate string) bool {
	return mangleBuiltins[predicate]
}

// getAvailablePredicates returns a sorted list of available predicates for error messages.
func (sv *SchemaValidator) getAvailablePredicates() []string {
	predicates := make([]string, 0, len(sv.declaredPredicates))
	for p := range sv.declaredPredicates {
		predicates = append(predicates, p)
	}
	sort.Strings(predicates)
	return predicates
}

// IsDeclared checks if a predicate is declared.
func (sv *SchemaValidator) IsDeclared(predicate string) bool {
	return sv.declaredPredicates[predicate]
}

// GetDeclaredPredicates returns all declared predicate names.
func (sv *SchemaValidator) GetDeclaredPredicates() []string {
	return sv.getAvailablePredicates()
}

// GetArity returns the expected arity for a predicate, or -1 if unknown.
func (sv *SchemaValidator) GetArity(predicate string) int {
	if arity, ok := sv.predicateArities[predicate]; ok {
		return arity
	}
	return -1
}

// CheckArity validates that a predicate is called with the correct number of arguments.
// Returns nil if arity matches or is unknown, error otherwise.
func (sv *SchemaValidator) CheckArity(predicate string, actualArity int) error {
	expectedArity := sv.GetArity(predicate)
	if expectedArity < 0 {
		// Unknown arity - skip check
		return nil
	}
	if expectedArity != actualArity {
		return fmt.Errorf("arity mismatch for %s: expected %d arguments, got %d",
			predicate, expectedArity, actualArity)
	}
	return nil
}

// SetPredicateArity sets the expected arity for a predicate.
// This can be used to load arities from corpus or other sources.
func (sv *SchemaValidator) SetPredicateArity(predicate string, arity int) {
	sv.predicateArities[predicate] = arity
}
