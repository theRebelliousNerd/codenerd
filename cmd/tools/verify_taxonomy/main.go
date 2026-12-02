package main

import (
	"fmt"
	"io"
	"os"

	"codenerd/internal/features"
	"codenerd/internal/perception"
)

func main() {
	os.Exit(verify(os.Stdout, features.IsTaxonomyFastEnabled(), perception.DebugTaxonomy))
}

// Exit 77 is an explicit skip, as used by test harnesses. A caller can
// distinguish a skipped sweep from a verified one without parsing prose.
func verify(w io.Writer, skip bool, classify func(string) (string, string, float64, string)) int {
	fmt.Fprintln(w, "==================================================")
	fmt.Fprintln(w, "   MANGLE TAXONOMY VERIFICATION PROTOCOL")
	fmt.Fprintln(w, "==================================================")
	if skip {
		fmt.Fprintln(w, "SKIPPED: taxonomy_fast is enabled; no scenarios were run")
		return 77
	}

	scenarios := []struct {
		Input    string
		Expected string
		Why      string
	}{
		{
			Input:    "review this code",
			Expected: "/review",
			Why:      "Direct keyword match (Regex)",
		},
		{
			Input:    "check for vulnerabilities",
			Expected: "/security",
			Why:      "Keyword 'vulnerabilities' maps to /security",
		},
		{
			Input:    "fix the security bug in auth.go",
			Expected: "/security",
			Why:      "Hybrid: 'fix' (Coder) vs 'security' (Reviewer). Mangle inference should boost /security context.",
		},
		{
			Input:    "verify the test coverage",
			Expected: "/test",
			Why:      "Mangle Inference: 'verify' + 'coverage' boosts /test.",
		},
		{
			Input:    "debug this panic in the stacktrace",
			Expected: "/debug",
			Why:      "Mangle Inference: 'stacktrace' boosts /debug over generic /fix.",
		},
	}

	passed := 0
	for _, s := range scenarios {
		fmt.Fprintf(w, "\n>>> Input: %q\n", s.Input)
		fmt.Fprintf(w, "    Goal:  %s (%s)\n", s.Expected, s.Why)

		verb, cat, conf, shard := classify(s.Input)

		status := "❌ FAIL"
		if verb == s.Expected {
			status = "✅ PASS"
			passed++
		}

		fmt.Fprintf(w, "    Result: %s [%s] (Conf: %.2f) -> Shard: %s\n", verb, cat, conf, shard)
		fmt.Fprintf(w, "    Status: %s\n", status)
	}

	fmt.Fprintf(w, "\nVERIFICATION COMPLETE: %d/%d scenarios passed\n", passed, len(scenarios))
	if passed != len(scenarios) {
		return 1
	}
	return 0
}
