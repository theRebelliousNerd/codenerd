package mangle

import (
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/functional"
)

func sourceProbeTerm(t *testing.T, expression string) ast.BaseTerm {
	t.Helper()
	atom, err := ParseAtom("clock_sample(" + expression + ")")
	if err != nil || len(atom.Args) != 1 {
		t.Fatalf("parse %q = %v, %v", expression, atom, err)
	}
	return atom.Args[0]
}

func TestGroundSourceExactTemporalOperationsMatchPinned(t *testing.T) {
	for _, expression := range []string{
		`fn:time:parse_rfc3339("2262-04-11T23:47:16.854775807Z")`,
		`fn:time:parse_rfc3339("1677-09-21T00:12:43.145224192Z")`,
		`fn:time:parse_civil("1970-01-01T00:00:00.012345678","UTC")`,
		`fn:time:add(fn:time:from_unix_nanos(-9223372036854775808),fn:duration:from_nanos(1))`,
		`fn:time:sub(fn:time:from_unix_nanos(-9223372036854775808),fn:time:from_unix_nanos(0))`,
		`fn:time:trunc(fn:time:from_unix_nanos(1999999999),/second)`,
		`fn:time:trunc_civil(fn:time:parse_rfc3339("2026-12-03T00:00:00Z"),"UTC",/week)`,
		`fn:time:add_civil(fn:time:parse_rfc3339("2026-01-31T01:30:00Z"),"UTC",1,/month)`,
		`fn:duration:add(fn:duration:from_nanos(-9223372036854775808),fn:duration:parse("1ns"))`,
		`fn:duration:mult(fn:duration:parse("1ns"),-9223372036854775808)`,
		`fn:duration:sum([fn:duration:parse("2ns"),fn:duration:parse("3ns")])`,
		`fn:duration:from_hours(0.125)`,
		`fn:duration:from_minutes(0.25)`,
		`fn:duration:from_seconds(0.125)`,
		`fn:interval:duration(fn:pair(fn:time:from_unix_nanos(-7),fn:time:from_unix_nanos(2)))`,
		`fn:time:from_unix_nanos(fn:plus(4,fn:mult(5,3)))`,
		`fn:plus(9223372036854775807,1)`, // An ordinary number retains pinned evaluation semantics.
	} {
		t.Run(expression, func(t *testing.T) {
			term := sourceProbeTerm(t, expression)
			pinned, err := functional.EvalExpr(term, nil)
			if err != nil {
				t.Fatalf("pinned evaluator: %v", err)
			}
			got, err := EvalGroundSource(term)
			if err != nil || !got.Equals(pinned) {
				t.Fatalf("checked result = %v, %v; pinned = %v", got, err, pinned)
			}
		})
	}
}

func TestGroundSourceRejectsInvalidTemporalExpressions(t *testing.T) {
	for _, tc := range []struct{ name, expression, reason string }{
		{"civil parse", `fn:time:parse_civil("2500-01-01T00:00:00","UTC")`, "range"},
		{"civil add", `fn:time:add_civil(fn:time:from_unix_nanos(9223372036854775807),"UTC",1,/day)`, "range"},
		{"large civil add", `fn:time:add_civil(fn:time:from_unix_nanos(0),"UTC",-9223372036854775808,/week)`, "range"},
		{"date truncation", `fn:time:trunc(fn:time:from_unix_nanos(-9223372036854775808),/second)`, "range"},
		{"civil truncation", `fn:time:trunc_civil(fn:time:from_unix_nanos(-9223372036854775808),"UTC",/month)`, "range"},
		{"difference", `fn:time:sub(fn:time:from_unix_nanos(9223372036854775807),fn:time:from_unix_nanos(-1))`, "range"},
		{"addition", `fn:duration:add(fn:duration:from_nanos(-9223372036854775808),fn:duration:parse("-1ns"))`, "range"},
		{"reduction", `fn:duration:sum([fn:duration:from_nanos(9223372036854775807),fn:duration:parse("1ns")])`, "range"},
		{"seconds", `fn:duration:from_seconds(9223372037)`, "range"},
		{"minutes", `fn:duration:from_minutes(153722868)`, "range"},
		{"hours", `fn:duration:from_hours(-2562048)`, "range"},
		{"interval", `fn:interval:duration(fn:pair(fn:time:from_unix_nanos(-2),fn:time:from_unix_nanos(9223372036854775806)))`, "range"},
		{"integer operand", `fn:time:from_unix_nanos(fn:plus(9223372036854775807,1))`, "range"},
		{"integer sum", `fn:duration:from_nanos(fn:sum([9223372036854775807,1]))`, "range"},
		{"integer division", `fn:duration:from_nanos(fn:div(-9223372036854775808,-1))`, "range"},
		{"unbound", `fn:time:add(When,fn:duration:from_nanos(1))`, "ground"},
		{"arity", `fn:duration:mult()`, "arguments"},
		{"clock", `fn:time:year(fn:time:now())`, "current time"},
		{"host timezone", `fn:time:parse_civil("1970-01-01T00:00:00","Local")`, "depends on the host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalGroundSource(sourceProbeTerm(t, tc.expression))
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("checked result = %v, %v; expected %q error", got, err, tc.reason)
			}
		})
	}
}
