package synth

import (
	"math"
	"strings"
	"testing"

	manglepkg "codenerd/internal/mangle"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/stretchr/testify/require"
)

func requireSourceFloat(t *testing.T, term ast.BaseTerm, want float64) {
	t.Helper()
	value, ok := term.(ast.Constant)
	require.True(t, ok, "parsed %T (%s)", term, term)
	require.Equal(t, ast.Float64Type, value.Type, "native type of %s", term)
	got, err := value.Float64Value()
	require.NoError(t, err)
	require.Equal(t, math.Float64bits(want), math.Float64bits(got))
}

func TestSynthFloatSourceReparsesFactsAndRules(t *testing.T) {
	whole := ExprSpec{Kind: "float", Value: "2"}
	negativeZero := math.Copysign(0, -1)
	zero := ExprSpec{Kind: "float", Float: new(negativeZero)}
	variable := ExprSpec{Kind: "var", Value: "X"}
	spec := Spec{Format: FormatV1, Program: ProgramSpec{
		Clauses: []ClauseSpec{
			{Head: AtomSpec{Pred: "samples", Args: []ExprSpec{
				whole, zero, {Kind: "number", Value: "2"}, {Kind: "string", Value: "2"},
				{Kind: "list", Args: []ExprSpec{
					{Kind: "float", Float: new(math.SmallestNonzeroFloat64)},
					{Kind: "map", Args: []ExprSpec{{Kind: "name", Value: "/max"}, {Kind: "float", Float: new(math.MaxFloat64)}}},
				}},
			}}},
			{
				Head: AtomSpec{Pred: "rank", Args: []ExprSpec{whole}},
				Body: []TermSpec{
					{Kind: "atom", Atom: &AtomSpec{Pred: "input", Args: []ExprSpec{variable, zero}}},
					{Kind: "not", Atom: &AtomSpec{Pred: "blocked", Args: []ExprSpec{whole}}},
					{Kind: "eq", Left: &variable, Right: &whole},
					{Kind: "neq", Left: &zero, Right: &variable},
					{Kind: "cmp", Op: "lt", Left: &variable, Right: &whole},
				},
				Transform: &TransformSpec{Statements: []TransformStmtSpec{
					{Kind: "do", Fn: ExprSpec{Kind: "apply", Function: "fn:group_by", Args: []ExprSpec{whole}}},
					{Kind: "let", Var: "Y", Fn: ExprSpec{Kind: "apply", Function: "fn:list", Args: []ExprSpec{zero}}},
				}},
			},
		},
	}}
	options := DefaultOptions()
	options.SkipAnalysis = true
	result, err := Compile(spec, options)
	require.NoError(t, err)
	unit, err := manglepkg.ParseUnit(strings.NewReader(result.Source))
	require.NoError(t, err)
	require.Len(t, unit.Clauses, 2)
	args := unit.Clauses[0].Head.Args
	requireSourceFloat(t, args[0], 2)
	requireSourceFloat(t, args[1], negativeZero)
	require.Equal(t, ast.Number(2), args[2])
	require.Equal(t, ast.String("2"), args[3])
	list := args[4].(ast.ApplyFn)
	requireSourceFloat(t, list.Args[0], math.SmallestNonzeroFloat64)
	requireSourceFloat(t, list.Args[1].(ast.ApplyFn).Args[1], math.MaxFloat64)

	rule := unit.Clauses[1]
	requireSourceFloat(t, rule.Head.Args[0], 2)
	requireSourceFloat(t, rule.Premises[0].(ast.Atom).Args[1], negativeZero)
	requireSourceFloat(t, rule.Premises[1].(ast.NegAtom).Atom.Args[0], 2)
	requireSourceFloat(t, rule.Premises[2].(ast.Eq).Right, 2)
	requireSourceFloat(t, rule.Premises[3].(ast.Ineq).Left, negativeZero)
	requireSourceFloat(t, rule.Premises[4].(ast.Atom).Args[1], 2)
	requireSourceFloat(t, rule.Transform.Statements[0].Fn.Args[0], 2)
	requireSourceFloat(t, rule.Transform.Statements[1].Fn.Args[0], negativeZero)
}

func TestSynthFloatSourceReparsesDeclarations(t *testing.T) {
	zero := ExprSpec{Kind: "float", Value: "-0"}
	whole := ExprSpec{Kind: "float", Value: "0x1.4p2"}
	spec := Spec{Format: FormatV1, Program: ProgramSpec{
		Package: &PackageSpec{Name: "fixture", Atoms: []AtomSpec{{Pred: "meta", Args: []ExprSpec{zero}}}},
		Use:     []UseSpec{{Name: "dependency", Atoms: []AtomSpec{{Pred: "meta", Args: []ExprSpec{whole}}}}},
		Decls: []DeclSpec{{
			Atom:      AtomSpec{Pred: "schema", Args: []ExprSpec{{Kind: "var", Value: "X"}}},
			Descr:     []AtomSpec{{Pred: "metadata", Args: []ExprSpec{whole}}},
			Bounds:    []BoundSpec{{Terms: []ExprSpec{whole}}},
			Inclusion: []AtomSpec{{Pred: "related", Args: []ExprSpec{zero}}},
		}},
	}}
	options := DefaultOptions()
	options.SkipAnalysis = true
	result, err := Compile(spec, options)
	require.NoError(t, err)
	unit, err := manglepkg.ParseUnit(strings.NewReader(result.Source))
	require.NoError(t, err)
	require.Len(t, unit.Decls, 3)
	requireSourceFloat(t, unit.Decls[0].Descr[1].Args[0], math.Copysign(0, -1))
	requireSourceFloat(t, unit.Decls[1].Descr[1].Args[0], 5)
	decl := unit.Decls[2]
	require.Equal(t, ast.Variable{Symbol: "X"}, decl.DeclaredAtom.Args[0])
	requireSourceFloat(t, decl.Descr[0].Args[0], 5)
	requireSourceFloat(t, decl.Bounds[0].Bounds[0], 5)
	requireSourceFloat(t, decl.Constraints.Consequences[0].Args[0], math.Copysign(0, -1))
}

func TestSynthFloatSourceFromResponse(t *testing.T) {
	for _, input := range []struct {
		field string
		want  float64
	}{
		{`"value":"2"`, 2},
		{`"float":-0`, math.Copysign(0, -1)},
		{`"value":"2e20"`, 2e20},
	} {
		t.Run(input.field, func(t *testing.T) {
			raw := `{"format":"mangle_synth_v1","program":{"clauses":[{"head":{"pred":"sample","args":[{"kind":"float",` + input.field + `}]}}]}}`
			result, err := FromResponse(raw, DefaultOptions())
			require.NoError(t, err)
			unit, err := manglepkg.ParseUnit(strings.NewReader(result.Source))
			require.NoError(t, err)
			requireSourceFloat(t, unit.Clauses[0].Head.Args[0], input.want)
		})
	}
}

func TestSynthFloatSourceRejectsNonFiniteValues(t *testing.T) {
	options := DefaultOptions()
	options.SkipAnalysis = true
	for _, input := range []struct {
		name string
		expr ExprSpec
		path string
	}{
		{"nan literal", ExprSpec{Kind: "float", Float: new(math.NaN())}, ".float"},
		{"positive infinity literal", ExprSpec{Kind: "float", Float: new(math.Inf(1))}, ".float"},
		{"negative infinity literal", ExprSpec{Kind: "float", Float: new(math.Inf(-1))}, ".float"},
		{"nan string", ExprSpec{Kind: "float", Value: "NaN"}, ".value"},
		{"infinite string", ExprSpec{Kind: "float", Value: "+Infinity"}, ".value"},
		{"negative infinite string", ExprSpec{Kind: "float", Value: "-Inf"}, ".value"},
	} {
		t.Run(input.name, func(t *testing.T) {
			spec := Spec{Format: FormatV1, Program: ProgramSpec{Clauses: []ClauseSpec{
				{Head: AtomSpec{Pred: "sample", Args: []ExprSpec{input.expr}}},
			}}}
			const field = "program.clauses[0].head.args[0]"
			for _, err := range []error{ValidateSpec(spec, options), func() error {
				_, err := Compile(spec, options)
				return err
			}()} {
				require.ErrorContains(t, err, field+input.path)
				require.ErrorContains(t, err, "finite")
			}
		})
	}
	const raw = `{"format":"mangle_synth_v1","program":{"clauses":[{"head":{"pred":"sample","args":[{"kind":"float","value":"NaN"}]}}]}}`
	result, err := FromResponse(raw, options)
	require.ErrorContains(t, err, "finite")
	require.Empty(t, result.Source)
}
