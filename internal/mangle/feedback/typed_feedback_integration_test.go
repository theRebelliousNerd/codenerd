package feedback_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/mangle"
	"codenerd/internal/mangle/feedback"

	"github.com/stretchr/testify/require"
)

type scriptedRule string

func (r scriptedRule) Complete(context.Context, string, string) (string, error) {
	return string(r), nil
}

func TestFeedbackPreservesNativeLiteralMeaning(t *testing.T) {
	const schema = `
Decl feedback_text(Text) bound [/string].
Decl feedback_alternative(Value) bound [/name] bound [/string].
Decl feedback_number(Value) bound [/float64].
Decl feedback.number(Value) bound [/float64].
Decl feedback_bytes(Value) bound [/bytes].
Decl feedback_out(Text) bound [/string].
Decl feedback_bytes_out(Value) bound [/bytes].
Decl feedback_name(Value) bound [/name].
Decl feedback_name_out(Value) bound [/name].
`
	const input = `
feedback_text("active").
feedback_text("active.v1").
feedback_alternative("active").
feedback_number(1.25).
feedback.number(1.25).
feedback_bytes(b"\xff").
feedback_name(/ready).
`
	k, err := core.NewRealKernelWithWorkspace(t.TempDir())
	require.NoError(t, err)
	k.SetSchemas(k.GetSchemas() + "\n" + schema)
	require.NoError(t, k.Evaluate())

	const multiline = "feedback_out(`first\nCONFIDENCE: this is data\nlast`) :- feedback_text(\"active\")."
	jsonBody, err := json.Marshal(map[string]string{"rule": multiline})
	require.NoError(t, err)
	for _, test := range []struct {
		name, response, expectedRule, query string
	}{
		{"bare_string", `feedback_out("active") :- feedback_text("active").`, `feedback_out("active") :- feedback_text("active").`, `feedback_out("active")`},
		{"declared_string_alternative", `feedback_out("active") :- feedback_alternative("active").`, `feedback_out("active") :- feedback_alternative("active").`, `feedback_out("active")`},
		{"bare_decimal", `feedback_out(Text) :- feedback_text(Text), feedback_number(1.25).`, `feedback_out(Text) :- feedback_text(Text), feedback_number(1.25).`, `feedback_out("active")`},
		{"prose_before_decimal", "Résumé of the proposed relation.\n" + `feedback_out(Text) :- feedback_text(Text), feedback_number(1.25).` + "\nThis uses the observed value.", `feedback_out(Text) :- feedback_text(Text), feedback_number(1.25).`, `feedback_out("active")`},
		{"prose_before_literal_period", "This is the relation.\n" + `feedback_out("v1.2") :- feedback_text("active.v1").` + "\nThe label is preserved.", `feedback_out("v1.2") :- feedback_text("active.v1").`, `feedback_out("v1.2")`},
		{"prose_before_qualified_predicate", "This is the relation.\n" + `feedback_out("active") :- feedback.number(1.25).` + "\nThe qualified input is preserved.", `feedback_out("active") :- feedback.number(1.25).`, `feedback_out("active")`},
		{"prose_before_qualified_rule_admitted", "This proposal uses the qualified observation.\n" + `feedback_out("qualified.v2") :- feedback.number(1.25), feedback_text("active.v1").` + "\nThe grounded label stays the same.", `feedback_out("qualified.v2") :- feedback.number(1.25), feedback_text("active.v1").`, `feedback_out("qualified.v2")`},
		{"quoted_prose_decoy", "An example of the syntax is \"other(X) :- some.thing(X).\".\n" + `feedback_out("active") :- feedback_text("active").`, `feedback_out("active") :- feedback_text("active").`, `feedback_out("active")`},

		{"single_quoted_escape", `feedback_out('a\\+b') :- feedback_text("active").`, `feedback_out('a\\+b') :- feedback_text("active").`, `feedback_out('a\\+b')`},
		{"byte_literal", `feedback_bytes_out(b"\xff") :- feedback_bytes(b"\xff").`, `feedback_bytes_out(b"\xff") :- feedback_bytes(b"\xff").`, `feedback_bytes_out(b"\xff")`},
		{"json_long_literal", string(jsonBody), multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"fenced_long_literal", "Here is the rule\n```mangle\n" + multiline + "\n```\n", multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"labeled_long_literal", "RULE: " + multiline + "\nCONFIDENCE: 1\nRATIONALE: fixture\n", multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"declared_comment_source_without_repair", "# local fixture\n" + `feedback_out("active").`, "# local fixture\n" + `feedback_out("active").`, `feedback_out("active")`},
		{"name_slot_repair", `feedback_name_out("ready") :- feedback_name("ready").`, "", `feedback_name_out(/ready)`},
		{"ambiguous_inline_rule_does_not_promote_premise", "An incomplete inline proposal: " + `feedback_out(X) :- feedback_name(/ready).`, "", ""},
		{"prose_before_unbound_head_refused", "Here is the relation.\n" + `feedback_out(X) :- feedback.number(1.25).` + "\nThis cannot bind the head value.", "", ""},
		{"unbound_head_refused", `feedback_out(X) :- feedback_text("active").`, "", ""},
		{"comment_before_undeclared_fact_refused", "# fixture\nundeclared_feedback_fact(7).", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := feedback.DefaultConfig()
			cfg.MaxRetries = 1
			if test.name == "declared_comment_source_without_repair" {
				cfg.EnableAutoRepair = false
			}
			loop := feedback.NewFeedbackLoop(cfg)
			loop.UpdateFromProgramInfo(k.GetProgramInfo())
			if test.expectedRule != "" {
				// Prove the unsanitized source parses and derives in stock Mangle.
				require.NoError(t, mangleEvaluationContains(t, schema+input+test.expectedRule, test.query))
			}
			if test.name == "prose_before_qualified_predicate" {
				extracted := feedback.ExtractRuleFromResponse(test.response)
				require.Equal(t, test.expectedRule, extracted)
				require.NoError(t, k.HotLoadRule(extracted))
				require.NoError(t, mangleEvaluationContains(t, schema+input+extracted, test.query))
				return
			}
			got, err := loop.GenerateAndValidate(t.Context(), scriptedRule(test.response), k, "", "derive the fixture", "test")
			if test.query == "" {
				if test.name == "prose_before_unbound_head_refused" {
					require.Equal(t, `feedback_out(X) :- feedback.number(1.25).`, feedback.ExtractRuleFromResponse(test.response))
				}
				require.Error(t, err)
				require.False(t, got.Valid)
				require.NotEmpty(t, got.Errors)
				if test.name == "comment_before_undeclared_fact_refused" {
					direct := loop.ValidateOnly(test.response, k)
					require.False(t, direct.Valid)
					require.NotEmpty(t, direct.Errors)
				}
				return
			}
			require.NoError(t, err, "diagnostics: %.1000s", fmt.Sprint(got.Errors))
			require.True(t, got.Valid)
			require.Equal(t, 1, got.Attempts)
			require.NoError(t, mangleEvaluationContains(t, schema+input+got.Rule, test.query))
			if test.expectedRule != "" {
				require.Equal(t, test.expectedRule, got.Rule)
				require.False(t, got.AutoFixed)
				if test.name == "byte_literal" || test.name == "declared_comment_source_without_repair" {
					direct := loop.ValidateOnly(test.expectedRule, k)
					require.True(t, direct.Valid, "diagnostics: %+v", direct.Errors)
					require.Equal(t, test.expectedRule, direct.Sanitized)
				}
			} else {
				require.True(t, got.AutoFixed)
			}
		})
	}
}

func mangleEvaluationContains(t *testing.T, program, query string) error {
	t.Helper()
	eng, err := mangle.NewEngine(mangle.DefaultConfig(), nil)
	if err != nil {
		return err
	}
	defer eng.Close()
	if err := eng.LoadSchemaString(program); err != nil {
		return err
	}
	if err := eng.Evaluate(); err != nil {
		return err
	}
	rows, err := eng.Query(t.Context(), query)
	if err != nil {
		return err
	}
	if len(rows.Bindings) != 1 {
		return fmt.Errorf("query %s derived %d rows from %s", query, len(rows.Bindings), strings.TrimSpace(program))
	}
	return nil
}
