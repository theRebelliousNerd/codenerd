package mangle

import (
	"strings"
	"testing"
)

func TestSchemaValidationCompleteAndIncompleteSourceDiagnostics(t *testing.T) {
	sv := NewSchemaValidator(`
Decl metric_value(X) bound [/number].
Decl metrics.input(X) bound [/number].
Decl metrics.input(X,Y) bound [/number,/number].
`, "")
	if err := sv.LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	protection := LearnedHeadProtection{HostOnly: map[string]string{"host_metric": "host fixture witness"}}
	for _, test := range []struct {
		name, source, learned, hotLoad string
	}{
		{"complete", "current_metric(X) :- metric_value(X).", "", ""},
		{"omitted terminator", "current_metric(X) :- metric_value(X)", "", ""},
		{"comments and overload", "# ignored :- decoy(X).\ncurrent_metric(X) :- metrics.input(X, 3).", "", ""},
		{"wrong qualified arity", "current_metric(X) :- metrics.input(X, 3, 4).", "schema declares arities [1 2]", "schema declares arities [1 2]"},
		{"later unknown premise", "first(X) :- metric_value(X). second(X) :- unavailable(X).", "undefined predicates: [unavailable]", "undefined predicates: [unavailable]"},
		{"malformed fallback", "current_metric(X) :- unavailable(X", "undefined predicates: [unavailable]", "parse error:"},
		{"protected later head", "first(X) :- metric_value(X). host_metric(1).", "host fixture witness", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, result := range []struct {
				route, expected string
				err             error
			}{
				{"protected learned", test.learned, sv.ValidateLearnedRuleProtected(test.source, protection)},
				{"schema hot load", test.hotLoad, sv.HotLoadRule(test.source)},
			} {
				t.Logf("%s: %v", result.route, result.err)
				if result.expected == "" {
					if result.err != nil {
						t.Errorf("%s returned %v", result.route, result.err)
					}
				} else if result.err == nil || !strings.Contains(result.err.Error(), result.expected) {
					t.Errorf("%s error = %v, want %q", result.route, result.err, result.expected)
				}
			}
		})
	}
}
