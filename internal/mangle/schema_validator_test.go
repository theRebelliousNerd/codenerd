package mangle

import (
	"fmt"
	"strings"
	"testing"
)

// TestNewSchemaValidator tests validator construction.
func TestNewSchemaValidator(t *testing.T) {
	sv := NewSchemaValidator("", "")
	if sv == nil {
		t.Fatal("Expected non-nil validator")
	}
	if sv.declaredPredicates == nil {
		t.Error("Expected declaredPredicates map to be initialized")
	}
	if sv.predicateArities == nil {
		t.Error("Expected predicateArities map to be initialized")
	}
	// TODO: TEST_GAP - Concurrent map access for declaredPredicates
	// TODO: TEST_GAP - Concurrent reads and writes using HotLoadRule and ValidateRule to trigger race panic.
}

// TestLoadDeclaredPredicates tests predicate extraction from schemas.
func TestLoadDeclaredPredicates(t *testing.T) {
	schemas := `
# Core predicates
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
`
	sv := NewSchemaValidator(schemas, "")
	err := sv.LoadDeclaredPredicates()
	if err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	// Check that predicates were extracted
	if !sv.IsDeclared("user_intent") {
		t.Error("Expected user_intent to be declared")
	}
	if !sv.IsDeclared("file_topology") {
		t.Error("Expected file_topology to be declared")
	}
	if !sv.IsDeclared("next_action") {
		t.Error("Expected next_action to be declared")
	}

	// TODO: Missing Test: Nil/Missing learned text. Verify behavior when learnedText is empty but schemasText is populated.
	// TODO: TEST_GAP - Behavior when schemasText is empty but learnedText contains schemas.
	// Check that undeclared predicate returns false
	if sv.IsDeclared("nonexistent_predicate") {
		t.Error("Expected nonexistent_predicate to not be declared")
	}

	// TODO: TEST_GAP - Conflicting schema declarations (multiple arities)
	// TODO: TEST_GAP - Schema text containing embedded null bytes or binary payloads.
}

// TestGetArity tests arity extraction from declarations.
func TestGetArity(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
Decl diagnostic(File, Line, Col, Msg, Severity) bound [/string, /number, /number, /string, /name].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name          string
		predicate     string
		expectedArity int
	}{
		{"user_intent has 5 args", "user_intent", 5},
		{"file_topology has 1 arg", "file_topology", 1},
		{"next_action has 1 arg", "next_action", 1},
		{"diagnostic has 5 args", "diagnostic", 5},
		{"unknown predicate returns -1", "unknown_pred", -1},
		// TODO: Missing Test: Type declaration comma vulnerability. E.g., `Decl generic_map(Map) bound [/string]` with a comma inside a bound term. `extractDeclsFromText` counts commas directly and will miscount those.
	}

	// TODO: TEST_GAP - Malformed syntax (missing parens, trailing commas)
	// TODO: TEST_GAP - Extract arity from complex type bounds with nested commas (e.g., bound [fn(/a, /b)]).
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			arity := sv.GetArity(tt.predicate)
			if arity != tt.expectedArity {
				t.Errorf("GetArity(%s) = %d, want %d", tt.predicate, arity, tt.expectedArity)
			}
		})
	}
}

// TestCheckArity tests arity validation.
func TestCheckArity(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name        string
		predicate   string
		actualArity int
		expectError bool
	}{
		{"correct arity passes", "user_intent", 5, false},
		{"wrong arity fails", "user_intent", 3, true},
		{"wrong arity fails (too many)", "user_intent", 7, true},
		{"correct single arg passes", "file_topology", 1, false},
		// TODO: Missing Test: 0-arity predicates. E.g., `trigger()`. The parser might miscount an empty arg list if formatted with spaces `( )`.
		// {"zero arity passes", "trigger", 0, false},
		{"unknown predicate passes", "unknown_pred", 10, false},
		// TODO: Missing Test: String literal comma vulnerability. E.g., `diagnostic("/src/main.go", 10, 5, "Error: expected }, found EOF", /high)`. The parser ignores quote state and will miscount commas inside strings.
		// TODO: TEST_GAP - Extreme Arity inputs (>1000 arguments)
	}

	// TODO: TEST_GAP - Malformed syntax (missing parens, trailing commas)
	// TODO: TEST_GAP - Extract arity from complex type bounds with nested commas (e.g., bound [fn(/a, /b)]).
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sv.CheckArity(tt.predicate, tt.actualArity)
			if tt.expectError && err == nil {
				t.Errorf("CheckArity(%s, %d) expected error, got nil", tt.predicate, tt.actualArity)
			}
			if !tt.expectError && err != nil {
				t.Errorf("CheckArity(%s, %d) expected nil, got error: %v", tt.predicate, tt.actualArity, err)
			}
		})
	}
}

// TODO: Missing Test: Catastrophic Regex Backtracking (ReDoS). Inject 1MB of whitespace into a rule definition to ensure `ValidateRule` completes within bounded time.

// TODO: Missing Test: Extreme Arity and Recursive Nesting. Test a rule with 1,000 nested parenthesis levels and 10,000 arguments to verify O(N) performance bounds without stack overflows.

// TestSetPredicateArity tests manual arity setting.
func TestSetPredicateArity(t *testing.T) {
	sv := NewSchemaValidator("", "")

	// Initially unknown
	if sv.GetArity("custom_pred") != -1 {
		t.Error("Expected unknown arity for undeclared predicate")
	}

	// Set arity manually
	sv.SetPredicateArity("custom_pred", 3)

	// Now should be known
	if sv.GetArity("custom_pred") != 3 {
		t.Errorf("Expected arity 3, got %d", sv.GetArity("custom_pred"))
	}

	// Check arity validation with manually set arity
	if err := sv.CheckArity("custom_pred", 3); err != nil {
		t.Errorf("CheckArity with correct arity should pass: %v", err)
	}
	if err := sv.CheckArity("custom_pred", 5); err == nil {
		t.Error("CheckArity with wrong arity should fail")
	}
}

// TestValidateRule tests rule validation with declared predicates.
func TestValidateRule(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
Decl diagnostic(File, Line, Col, Msg, Severity) bound [/string, /number, /number, /string, /name].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name        string
		rule        string
		expectError bool
	}{
		{
			"valid rule with declared predicates",
			"next_action(/review) :- user_intent(_, /mutation, /review, _, _), file_topology(_).",
			false,
		},
		{
			"invalid rule with undefined predicate",
			"next_action(/review) :- undefined_predicate(X), file_topology(_).",
			true,
		},
		{
			"fact (no body) is valid",
			"file_topology(\"/src/main.go\").",
			false,
		},
		{
			"rule with only builtins in body is valid",
			"result(X) :- count(X).",
			false,
		},
		// TODO: Missing Test: Empty rule body / Dangling operator. E.g., `candidate_action(/test) :- .`
		// TODO: TEST_GAP - Empty rule body consisting only of whitespace `:-    .`
		// The regex `([a-z_][a-z0-9_]*)\s*\(` will find no matches, passing validation incorrectly.
	}

	// TODO: TEST_GAP - Malformed syntax (missing parens, trailing commas)
	// TODO: TEST_GAP - Extract arity from complex type bounds with nested commas (e.g., bound [fn(/a, /b)]).
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sv.ValidateRule(tt.rule)
			if tt.expectError && err == nil {
				t.Errorf("ValidateRule expected error for: %s", tt.rule)
			}
			if !tt.expectError && err != nil {
				t.Errorf("ValidateRule unexpected error for: %s: %v", tt.rule, err)
			}
		})
	}
}

// TestValidateRules tests validation of multiple rules at once.
func TestValidateRules(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name          string
		rules         []string
		expectedError int
	}{
		{
			"all valid rules",
			[]string{
				"next_action(/review) :- user_intent(_, /mutation, /review, _, _), file_topology(_).",
				"file_topology(\"/src/main.go\").",
			},
			0,
		},
		{
			"partial failure",
			[]string{
				"next_action(/review) :- user_intent(_, /mutation, /review, _, _), file_topology(_).",
				"next_action(/review) :- undefined_predicate(X).", // Invalid
			},
			1,
		},
		{
			"all failure",
			[]string{
				"next_action(/review) :- undefined1(X).",
				"next_action(/review) :- undefined2(X).",
			},
			2,
		},
		{
			"empty array",
			[]string{},
			0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errors := sv.ValidateRules(tt.rules)
			if len(errors) != tt.expectedError {
				t.Errorf("ValidateRules expected %d errors, got %d: %v", tt.expectedError, len(errors), errors)
			}
		})
	}
}

// TestValidateLearnedRule tests protection of forbidden learned heads.
func TestValidateLearnedRule(t *testing.T) {
	schemas := `
Decl permitted(Action) bound [/name].
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name        string
		rule        string
		expectError bool
	}{
		{
			"normal learned rule is valid",
			"candidate_action(/test) :- user_intent(_, _, /test, _, _).",
			false, // head predicates are valid; only body undefined predicates fail
		},
		{
			"learned rule for permitted is forbidden",
			"permitted(/dangerous) :- user_intent(_, _, _, _, _).",
			true,
		},
		{
			"learned rule for safe_action is forbidden",
			"safe_action(/rm) :- user_intent(_, _, _, _, _).",
			true,
		},
		// TODO: Missing Test: Unbalanced parentheses coercion. E.g., `user_intent(A, B, C`. The `validateHeadArity` depth loop might break early and silently allow it to pass.
		{
			"comment is valid",
			"# This is a comment",
			false,
		},
		// TODO: Missing Test: Whitespace/multiline coercion bypass. E.g., `  permitted(/dangerous) :- user_intent(_, _, _, _, _).`. The regex `(?m)^([a-z_][a-z0-9_]*)\s*\(` requires line start and misses indented forbidden heads.
		// TODO: TEST_GAP - String/Atom Confusion in Rule Bodies. `some_pred("fake_pred(X)")`
		{
			"empty line is valid",
			"",
			false,
		},
		// TODO: Null/Undefined/Empty: Test ValidateLearnedRule with completely empty string and empty array parameters.
		// TODO: Null/Undefined/Empty: Test resilience against null byte (\x00) injections in predicate names and strings.
		// TODO: Null/Undefined/Empty: Test Regex Denial of Service (ReDoS) with extreme whitespace density before parenthesis.
		// TODO: Null/Undefined/Empty: Test uninitialized state handling by calling LoadDeclaredPredicates on a nil map instance.
		// TODO: Null/Undefined/Empty: Test behavior when processing empty type bounds like `bound []`.
		// TODO: Null/Undefined/Empty: Test parser resilience against the 'Nothing' Rule (missing bodies or heads).
		// TODO: Null/Undefined/Empty: Test validation logic when schema file or learned rules file is completely empty.
		// TODO: Null/Undefined/Empty: Test handling of empty predicate arguments like `predicate() :- .`.

		// TODO: Type Coercion: Test type coercion behavior when mangle syntax passes a string to an expected number argument.
		// TODO: Type Coercion: Test regex bypass attempts by embedding fake rule definitions within string literals.
		// TODO: Type Coercion: Test unbalanced parentheses handling in validateHeadArity to ensure it errors instead of silently coercing.
		// TODO: Type Coercion: Test multiline coercion bypass by indenting forbidden heads to evade the ^ regex anchor.
		// TODO: Type Coercion: Test explicit prevention of redefining built-in predicates like `count` or `sum`.
		// TODO: Type Coercion: Test accurate tracking of escaped quotes (\") within strings during splitRuleBody.
		// TODO: Type Coercion: Test strict enforcement of Atom vs. String bindings to prevent silent disjoint joins.

		// TODO: User request Extremes: Test ValidateRule performance when rule body exceeds 50000 characters (extreme length campaigns).
		// TODO: User request Extremes: Test extreme arity handling by defining a Decl with 10,000 arguments.
		// TODO: User request Extremes: Test deep nesting limits to ensure stack exhaustion panics are prevented or recovered.
		// TODO: User request Extremes: Test memory usage during ValidateRule when processing a rule body with 1,000+ premises.
		// TODO: User request Extremes: Test case sensitivity and Unicode handling in predicate names.
		// TODO: User request Extremes: Test ValidateProgram execution time on multi-megabyte `learned.mg` files.
		// TODO: User request Extremes: Test memory stability when parsing extremely long (5MB+) string literals.
		// TODO: User request Extremes: Test infinite loop prevention with mutually recursive circular rule dependencies.
		// TODO: User request Extremes: Test processing limits for massive disjunctions (OR logic).
		// TODO: User request Extremes: Test rules that continuously bind thousands of distinct variables.

		// TODO: State Conflicts: Test race conditions when ValidateRule is called concurrently with LoadDeclaredPredicates state changes.
		// TODO: State Conflicts: Test for phantom state by sequentially loading contradictory schemas and verifying stale data is cleared.
		// TODO: State Conflicts: Test concurrent safety of HotLoadRule execution under heavy agent load.
		// TODO: State Conflicts: Ensure no data races exist when accessing the package-level mangleBuiltins map.
		// TODO: State Conflicts: Verify that ValidateProgram maintains shared AST state safety across concurrent evaluations.
		// TODO: State Conflicts: Ensure concurrent writes to error slices within validation functions are properly synchronized.
		// TODO: State Conflicts: Test that Read-Only validation operations do not inadvertently mutate internal map states.
		// TODO: State Conflicts: Simulate concurrent reloading of schemas.mg from disk while actively validating rules.
		// TODO: State Conflicts: Verify the thread-safety of the shared learnedAtomValidator instance during ValidateAtom.
		// TODO: TEST_GAP - Builtin redefinition attempts in learned rules
		// TODO: TEST_GAP - ReDoS payload vector. Extreme length whitespace before parenthesis.
		// TODO: TEST_GAP - Unicode/Case sensitivity in predicate names
	}

	// TODO: TEST_GAP - Malformed syntax (missing parens, trailing commas)
	// TODO: TEST_GAP - Extract arity from complex type bounds with nested commas (e.g., bound [fn(/a, /b)]).
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sv.ValidateLearnedRule(tt.rule)
			if tt.expectError && err == nil {
				t.Errorf("ValidateLearnedRule expected error for: %s", tt.rule)
			}
			if !tt.expectError && err != nil {
				t.Errorf("ValidateLearnedRule unexpected error for: %s: %v", tt.rule, err)
			}
		})
	}
}

// TestGetDeclaredPredicates tests retrieval of all declared predicates.
func TestGetDeclaredPredicates(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	predicates := sv.GetDeclaredPredicates()
	if len(predicates) != 3 {
		t.Errorf("Expected 3 predicates, got %d", len(predicates))
	}

	// Check all expected predicates are present
	expected := map[string]bool{"user_intent": true, "file_topology": true, "next_action": true}
	for _, p := range predicates {
		if !expected[p] {
			t.Errorf("Unexpected predicate: %s", p)
		}
		delete(expected, p)
	}
	if len(expected) > 0 {
		t.Errorf("Missing predicates: %v", expected)
	}
}

// TODO: Missing Test: Concurrent Map Reads and Writes. Go maps are not thread-safe. Test rapidly reading (ValidateRule) and writing (SetPredicateArity) simultaneously to expose race conditions.

// TODO: Missing Test: Phantom State Across Evaluations. Test calling LoadDeclaredPredicates multiple times with different/contradictory schemas to verify if stale map state persists.

// TestLearnedRulesExtractHeads tests that rule heads from learned.mg are extracted.
func TestLearnedRulesExtractHeads(t *testing.T) {
	schemas := `
Decl base_predicate(X) bound [/name].
`
	learned := `
# Learned rules
derived_fact(X) :- base_predicate(X).
another_derived(Y) :- derived_fact(Y).
`
	sv := NewSchemaValidator(schemas, learned)
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	// Base predicates from schemas should be declared
	if !sv.IsDeclared("base_predicate") {
		t.Error("Expected base_predicate to be declared")
	}

	// Head predicates from learned rules should also be declared
	if !sv.IsDeclared("derived_fact") {
		t.Error("Expected derived_fact to be declared (from learned head)")
	}
	if !sv.IsDeclared("another_derived") {
		t.Error("Expected another_derived to be declared (from learned head)")
	}
}

// TestValidateProgram tests program validation.
func TestValidateProgram(t *testing.T) {
	schemas := `
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
Decl file_topology(Path) bound [/string].
Decl next_action(Action) bound [/name].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name        string
		program     string
		expectError bool
		errContains string
	}{
		{
			name: "valid program",
			program: `
Decl user_intent(A, B, C, D, E).
Decl file_topology(A).
Decl next_action(A).
next_action(/review) :- user_intent(_, /mutation, /review, _, _), file_topology(_).
file_topology("/src/main.go").
`,
			expectError: false,
		},
		{
			name: "parse error",
			program: `
Decl user_intent(A, B, C, D, E).
Decl file_topology(A).
Decl next_action(A).
next_action(/review) :- user_intent(_, /mutation, /review, _, _, // missing parenthesis
`,
			expectError: true,
			errContains: "parse error",
		},
		{
			name: "analysis error (unbound variable)",
			program: `
Decl user_intent(A, B, C, D, E).
Decl file_topology(A).
Decl next_action(A).
next_action(X) :- user_intent(_, /mutation, /review, _, _), file_topology(_).
`,
			expectError: true,
			errContains: "analysis error",
		},
		{
			name: "validation error (undefined predicate)",
			program: `
Decl user_intent(A, B, C, D, E).
Decl file_topology(A).
Decl next_action(A).
next_action(/review) :- undefined_pred(X), file_topology(_).
`,
			expectError: true,
			errContains: "analysis error", // undefined predicate is caught by analysis first
		},
		{
			name: "valid program with comments and empty lines",
			program: `
Decl user_intent(A, B, C, D, E).
Decl file_topology(A).
Decl next_action(A).

# This is a comment

next_action(/review) :- user_intent(_, /mutation, /review, _, _), file_topology(_).

# Another comment
file_topology("/src/main.go").
`,
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sv.ValidateProgram(tt.program)
			if tt.expectError {
				if err == nil {
					t.Errorf("ValidateProgram expected error for: %s", tt.name)
				} else if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("ValidateProgram expected error containing %q, got: %v", tt.errContains, err)
				}
			} else if err != nil {
				t.Errorf("ValidateProgram unexpected error for: %s: %v", tt.name, err)
			}
		})
	}
}

func TestHotLoadRule(t *testing.T) {
	schemas := `
Decl permitted(Action) bound [/name].
Decl user_intent(ID, Category, Verb, Target, Constraint) bound [/string, /name, /name, /string, /string].
`
	sv := NewSchemaValidator(schemas, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("LoadDeclaredPredicates failed: %v", err)
	}

	tests := []struct {
		name        string
		rule        string
		expectError bool
		errContains string
	}{
		{
			name:        "valid rule with dot",
			rule:        "candidate_action(/test) :- user_intent(_, _, /test, _, _).",
			expectError: false,
		},
		{
			name:        "valid rule missing dot",
			rule:        "candidate_action(/test2) :- user_intent(_, _, /test2, _, _)",
			expectError: false, // Should append dot and pass
		},
		{
			name:        "empty rule",
			rule:        "   \t\n  ",
			expectError: true,
			errContains: "empty rule",
		},
		{
			name:        "parse error",
			rule:        "invalid rule syntax -- not datalog.",
			expectError: true,
			errContains: "parse error",
		},
		{
			name:        "forbidden head predicate",
			rule:        "permitted(/dangerous) :- user_intent(_, _, _, _, _).",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sv.HotLoadRule(tt.rule)
			if tt.expectError {
				if err == nil {
					t.Errorf("expected error, got nil")
				} else if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("expected error to contain %q, got: %v", tt.errContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			}
		})
	}
}

// TODO: Null/Undefined/Empty: Test LoadDeclaredPredicates with completely empty string and empty array parameters.
// TODO: Type Coercion: Test type coercion behavior when mangle syntax passes a string to an expected number argument.
// TODO: User request Extremes: Test ValidateRule performance when rule body exceeds 50000 characters (extreme length campaigns).
// TODO: State Conflicts: Test race conditions when ValidateRule is called concurrently with LoadDeclaredPredicates state changes.

// TODO: Null/Undefined/Empty: Test NewSchemaValidator with completely empty schema and learned text strings.
// TODO: Null/Undefined/Empty: Test ValidateRule with empty strings or only whitespace.
// TODO: Null/Undefined/Empty: Test empty rule bodies `head() :- .` vs `head() .`
// TODO: Null/Undefined/Empty: Test zero-arity predicates `trigger()` and their parsing.
// TODO: Null/Undefined/Empty: Test empty slices passed to ValidateRules([]string{}).
// TODO: Type Coercion: Test parsing string literals containing commas `pred("a,b")` which might miscount arguments.
// TODO: Type Coercion: Test commas within type bounds `Decl map(Map) bound [/string, /int]`.
// TODO: Type Coercion: Test validateHeadArity exiting early on malformed inputs like `pred(A, B, C`.
// TODO: User request Extremes: Test for Catastrophic Regex Backtracking (ReDoS) by injecting massive amounts of whitespace before parentheses.
// TODO: User request Extremes: Test extreme arity with predicates having 10,000+ arguments.
// TODO: User request Extremes: Test deep nesting of function bounds `fn(fn(fn(...)))` to ensure no stack overflow.
// TODO: User request Extremes: Test massive rule sizes exceeding 50,000 characters.
// TODO: State Conflicts: Test race conditions with concurrent calls to ValidateRule (read) and HotLoadRule or SetPredicateArity (write).
// TODO: State Conflicts: Test phantom state across evaluations when instantiating, validating, and mutating state simultaneously.

func TestSchemaValidator_LeadingCommentsPreserveFactValidation(t *testing.T) {
	validator := NewSchemaValidator("Decl temperature(Sensor, Degrees).", "")
	if err := validator.LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	validate := validator.ValidateLearnedRule
	for _, test := range []struct {
		name, source, diagnostic string
	}{
		{"allowed literal hash", `temperature("sensor #1", 20).`, ""},
		{"wrong arity", `temperature("sensor #1").`, "arity"},
		{"unknown fact", `humidity("sensor #1", 65).`, "undeclared predicate"},
	} {
		t.Run(test.name, func(t *testing.T) {
			direct := validate(test.source)
			if test.diagnostic == "" && direct != nil ||
				test.diagnostic != "" && (direct == nil || !strings.Contains(direct.Error(), test.diagnostic)) {
				t.Fatalf("uncommented validation = %v, want diagnostic %q", direct, test.diagnostic)
			}
			commented := validate(" \t# the heading mentions :- and a literal \"\r\n\n# second heading\n  " + test.source)
			if fmt.Sprint(commented) != fmt.Sprint(direct) {
				t.Errorf("comment-prefixed validation = %v, uncommented = %v", commented, direct)
			}
		})
	}
	for _, empty := range []string{" \t\r\n", "# heading only", " \n# first\r\n\t# second"} {
		if err := validate(empty); err != nil {
			t.Errorf("blank or comment-only input %q: %v", empty, err)
		}
	}
}

func TestSchemaValidator_QualifiedObservationPremises(t *testing.T) {
	const schemas = "Decl feedback.number(Value) bound [/float64].\nDecl feedback_out(Text) bound [/string].\nDecl feedback_note(Text) bound [/string]."
	validator := NewSchemaValidator(schemas, "")
	if err := validator.LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	if !validator.IsDeclared("feedback.number") || validator.IsDeclared("number") || validator.GetArity("feedback.number") != 1 {
		t.Error("qualified declaration inventory lost the full symbol or arity")
	}
	validate := validator.ValidateLearnedRule
	for _, test := range []struct {
		name, source, diagnostic string
	}{
		{"qualified premise", `feedback_out("active") :- feedback.number(1.25).`, ""},
		{"comparison and literal", `feedback_out("active") :- feedback.number(X), X > 1.0, X != "literal.missing(y)".`, ""},
		{"quoted premise argument", `feedback_out("active") :- feedback_note("literal.missing(y)").`, ""},
		{"misqualified premise", `feedback_out("active") :- other.number(1.25).`, "undefined predicates: [other.number]"},
		{"unqualified tail", `feedback_out("active") :- number(1.25).`, "undefined predicates: [number]"},
		{"incorrect qualified arity", `feedback_out("active") :- feedback.number(1.25, 2.5).`, "arity mismatch: feedback.number has 2 args but schema declares 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validate(test.source)
			if test.diagnostic == "" && err != nil ||
				test.diagnostic != "" && (err == nil || !strings.Contains(err.Error(), test.diagnostic)) {
				t.Errorf("validation = %v, want diagnostic %q", err, test.diagnostic)
			}
		})
	}
}

func TestSchemaValidator_QualifiedObservationOverloads(t *testing.T) {
	const unary = "Decl sample.measure(Value) bound [/number].\n"
	const binary = "Decl sample.measure(Value, Other) bound [/number, /number].\n"
	const fixtures = "Decl reported(Value) bound [/string].\n" +
		"# Decl comment.fake(Value).\n" +
		"reported(`inside a string\nDecl literal.fake(Value).\n`).\n"
	for index, declarations := range []string{binary + unary, unary + binary} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			schemas := fixtures + declarations
			validator := NewSchemaValidator(schemas, "")
			if err := validator.LoadDeclaredPredicates(); err != nil {
				t.Fatal(err)
			}
			if got := validator.GetArity("sample.measure"); got != index+1 {
				t.Errorf("legacy arity for declaration order %d = %d", index, got)
			}
			validator.SetPredicateArity("ordinary_observation", 4)
			if got := validator.GetArity("ordinary_observation"); got != 4 {
				t.Errorf("SetPredicateArity ordinary_observation = %d, want 4", got)
			}
			engine, err := NewEngine(DefaultConfig(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.LoadSchemaString(schemas + "\nsample.measure(1).\nsample.measure(1, 2)."); err != nil {
				t.Fatal(err)
			}
			if err := engine.Evaluate(); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"sample.measure(1)", "sample.measure(1, 2)"} {
				result, err := engine.Query(t.Context(), query)
				if err != nil || result == nil || len(result.Bindings) != 1 {
					t.Fatalf("native query %q = %v, %v", query, result, err)
				}
			}
			validate := validator.ValidateLearnedRule
			for _, candidate := range []struct{ body, diagnostic string }{
				{"sample.measure(1)", ""},
				{"sample.measure(1, 2)", ""},
				{"sample.measure(1, 2, 3)", "sample.measure has 3 args but schema declares arities [1 2]"},
				{"comment.fake(1)", "undefined predicates: [comment.fake]"},
				{"literal.fake(1)", "undefined predicates: [literal.fake]"},
			} {
				err := validate(`reported("ok") :- ` + candidate.body + ".")
				if candidate.diagnostic == "" && err != nil ||
					candidate.diagnostic != "" && (err == nil || !strings.Contains(err.Error(), candidate.diagnostic)) {
					t.Errorf("body %s: %v, want diagnostic %q", candidate.body, err, candidate.diagnostic)
				}
			}
		})
	}
}

func TestSchemaValidator_OrdinaryInventoryMatchesNativeDeclarations(t *testing.T) {
	const schema = "Decl sample_text(Text) bound [/string].\n" +
		"  Decl\n  sample_metric(Sensor,\n Degrees) bound [/string, /number].\n" +
		"Decl sample_overload(Value). Decl sample_overload(Value, Unit).\n" +
		"# Decl comment_metric(Value).\n" +
		"sample_text(`ordinary notes\nDecl literal_metric(Value).\n`).\n" +
		"fact_only_metric(1).\n"
	unit, err := ParseUnit(strings.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	native := map[string]int{}
	for _, declaration := range unit.Decls {
		symbol := declaration.DeclaredAtom.Predicate
		native[symbol.Symbol] = symbol.Arity
	}
	if native["sample_metric"] != 2 || native["sample_overload"] != 2 {
		t.Fatalf("native parser did not produce fixture declarations: %v", native)
	}
	for run := 0; run < 2; run++ {
		validator := NewSchemaValidator(schema, "")
		if err := validator.LoadDeclaredPredicates(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"sample_text", "sample_metric", "sample_overload"} {
			if !validator.IsDeclared(name) || validator.GetArity(name) != native[name] {
				t.Errorf("inventory %s: declared=%v arity=%d, want native arity %d", name, validator.IsDeclared(name), validator.GetArity(name), native[name])
			}
		}
		for _, name := range []string{"literal_metric", "comment_metric", "fact_only_metric", unit.Decls[0].DeclaredAtom.Predicate.Symbol} {
			if validator.IsDeclared(name) || validator.GetArity(name) != -1 {
				t.Errorf("non-declaration %q appeared in the inventory", name)
			}
		}
		if err := validator.ValidateRule(`sample_text(Sensor) :- sample_metric(Sensor, 20).`); err != nil {
			t.Errorf("declared premise rejected: %v", err)
		}
		if err := validator.ValidateRule(`sample_text("reading") :- literal_metric(1).`); err == nil || !strings.Contains(err.Error(), "literal_metric") {
			t.Errorf("undeclared literal-text premise: %v", err)
		}
	}
}
