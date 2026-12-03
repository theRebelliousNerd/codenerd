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
Decl feedback_bytes(Value) bound [/bytes].
Decl feedback_out(Text) bound [/string].
Decl feedback_bytes_out(Value) bound [/bytes].
Decl feedback_name(Value) bound [/name].
Decl feedback_name_out(Value) bound [/name].
`
	const input = `
feedback_text("active").
feedback_alternative("active").
feedback_number(1.25).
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
		{"single_quoted_escape", `feedback_out('a\\+b') :- feedback_text("active").`, `feedback_out('a\\+b') :- feedback_text("active").`, `feedback_out('a\\+b')`},
		{"byte_literal", `feedback_bytes_out(b"\xff") :- feedback_bytes(b"\xff").`, `feedback_bytes_out(b"\xff") :- feedback_bytes(b"\xff").`, `feedback_bytes_out(b"\xff")`},
		{"json_long_literal", string(jsonBody), multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"fenced_long_literal", "Here is the rule\n```mangle\n" + multiline + "\n```\n", multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"labeled_long_literal", "RULE: " + multiline + "\nCONFIDENCE: 1\nRATIONALE: fixture\n", multiline, "feedback_out(`first\nCONFIDENCE: this is data\nlast`)"},
		{"name_slot_repair", `feedback_name_out("ready") :- feedback_name("ready").`, "", `feedback_name_out(/ready)`},
		{"unbound_head_refused", `feedback_out(X) :- feedback_text("active").`, "", ""},
		{"comment_before_undeclared_fact_refused", "# fixture\nundeclared_feedback_fact(7).", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := feedback.DefaultConfig()
			cfg.MaxRetries = 1
			loop := feedback.NewFeedbackLoop(cfg)
			loop.UpdateFromProgramInfo(k.GetProgramInfo())
			if test.expectedRule != "" {
				// Prove the unsanitized source parses and derives in stock Mangle.
				require.NoError(t, mangleEvaluationContains(t, schema+input+test.expectedRule, test.query))
			}
			got, err := loop.GenerateAndValidate(t.Context(), scriptedRule(test.response), k, "", "derive the fixture", "test")
			if test.query == "" {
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
			require.NoError(t, err, "diagnostics: %+v", got.Errors)
			require.True(t, got.Valid)
			require.Equal(t, 1, got.Attempts)
			require.NoError(t, mangleEvaluationContains(t, schema+input+got.Rule, test.query))
			if test.expectedRule != "" {
				require.Equal(t, test.expectedRule, got.Rule)
				require.False(t, got.AutoFixed)
				if test.name == "byte_literal" {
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
