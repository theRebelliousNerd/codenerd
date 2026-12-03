package world

import (
	"slices"
	"strings"
	"testing"

	"codenerd/internal/mangle"
	"codenerd/internal/world/codemodel"
)

func TestMangleWorldAndCodeModelPreserveParserAcceptedSpans(t *testing.T) {
	const header = "Package example.demo!\r\nUse example.data!\r\n"
	statements := []string{
		"Decl example.answer(A) bound [/float].",
		"example.literal('). # pretend(x), [', \"double. # )\", b'bytes.,# [').",
		"example.raw(`raw. # ]\r\n( pretend(x),`, b`binary. # ]`).",
		"example.answer(X) :-\r\n  example.source(X, 'not_call(1). #'), X > .25, X < 3.14.",
		"example.other(/name.with.dots).",
		"example.unicode(X) ⟸ example.source(X, \"fake(X)\").",
	}
	raw := header + strings.Join(statements, "\r\n") + "\r\n"
	if _, err := mangle.ParseUnit(strings.NewReader(raw)); err != nil {
		t.Fatalf("pinned parser rejected fixture: %v", err)
	}

	spans := codemodel.SplitMangleStatements(raw)
	if len(spans) != len(statements) {
		t.Fatalf("statement count = %d, want %d: %+v", len(spans), len(statements), spans)
	}
	world, err := NewMangleCodeParser(t.TempDir()).Parse("example.mg", []byte(raw))
	if err != nil || len(world) != len(statements) {
		t.Fatalf("world model: elements=%+v err=%v", world, err)
	}
	model := codemodel.ParseMangle("example.mg", raw)
	if !model.Parsed || len(model.Elements) != len(statements) {
		t.Fatalf("CodeDOM model: parsed=%t elements=%+v", model.Parsed, model.Elements)
	}

	wantRefs := []string{"decl:example.answer/1", "fact:example.literal/3#1", "fact:example.raw/2#1", "rule:example.answer/1#1", "fact:example.other/1#1", "rule:example.unicode/1#1"}
	byteOffset, line := len(header), 3
	for i, want := range statements {
		s, w, e := spans[i], world[i], model.Elements[i]
		lastLine := line + strings.Count(want, "\n")
		if s.Start != byteOffset || s.End != byteOffset+len(want) || raw[s.Start:s.End] != want || s.StartLine != line || s.EndLine != lastLine {
			t.Fatalf("span %d: %+v", i, s)
		}
		if w.Ref != wantRefs[i] || w.Body != want || w.StartLine != line || w.EndLine != lastLine {
			t.Fatalf("world span %d: %+v", i, w)
		}
		normalized := codemodel.Normalize(want)
		if body := model.Source[e.Start:e.End]; body != normalized || e.Revision != codemodel.Revision(normalized) || e.StartLine != line || e.EndLine != lastLine {
			t.Fatalf("CodeDOM span %d: %+v body=%q", i, e, body)
		}
		byteOffset += len(want) + 2
		line = lastLine + 1
	}
	for _, i := range []int{3, 5} {
		if deps := codemodel.MangleBodyPredicates(statements[i]); !slices.Equal(deps, []string{"example.source"}) {
			t.Fatalf("statement %d dependencies = %v", i, deps)
		}
	}
}

func TestMangleModelKeepsCompleteSpansAroundInvalidSource(t *testing.T) {
	const src = "before().\ninvalid(@symbol).\nafter('literal # and .').\nunterminated("
	model := codemodel.ParseMangle("broken.mg", src)
	if model.Parsed || model.Err == nil {
		t.Fatal("invalid fixture unexpectedly accepted by pinned parser")
	}
	var names []string
	for _, elem := range model.Elements {
		names = append(names, elem.Name)
	}
	if !slices.Equal(names, []string{"before", "invalid", "after"}) {
		t.Fatalf("salvaged complete spans = %v", names)
	}
}

func TestMangleLexerKeepsAcceptedTokensInsideStatements(t *testing.T) {
	for _, test := range []struct {
		name, statement string
	}{
		{"single-quoted", "p('escape \\' and # ) .')."},
		{"backtick", "p(`# ] .\n[ ,`)."},
		{"single-quoted bytes", "p(b'# ] .')."},
		{"double-quoted bytes control", "p(b\"# ] .\")."},
		{"qualified head", "a.b(X) :- c(X)."},
		{"qualified body", "a(X) :- b.c(X)."},
		{"fraction without integral part", "a(X) :- b(X), X > .25."},
		{"decimal control", "a(X) :- b(X), X > 2.25."},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := test.statement + "\nnext()."
			if _, err := mangle.ParseUnit(strings.NewReader(src)); err != nil {
				t.Fatalf("pinned parser rejected fixture: %v", err)
			}
			got := codemodel.SplitMangleStatements(src)
			if len(got) != 2 || got[0].Text != test.statement || got[1].Text != "next()." {
				t.Fatalf("split accepted source into %+v", got)
			}
		})
	}
}

func TestMangleWorldAndCodeModelRecognizeCommentsBetweenTokens(t *testing.T) {
	const src = "Package# after keyword\nexample!\n" +
		"Decl# after keyword\np(X).\n" +
		"p# after name\n('literal #',).\n" +
		"zero(# before close\n).\n" +
		"layer(X) :- p# after body name\n(X).\n"
	if _, err := mangle.ParseUnit(strings.NewReader(src)); err != nil {
		t.Fatalf("pinned parser rejected fixture: %v", err)
	}
	model := codemodel.ParseMangle("comment.mg", src)
	world, err := NewMangleCodeParser(t.TempDir()).Parse("comment.mg", []byte(src))
	if !model.Parsed || err != nil || len(model.Elements) != 4 || len(world) != 4 {
		t.Fatalf("parsed=%t model=%+v world=%+v err=%v", model.Parsed, model.Elements, world, err)
	}
	wantRefs := []string{"decl:p/1", "fact:p/1#1", "fact:zero/0#1", "rule:layer/1#1"}
	for i, ref := range wantRefs {
		e := model.Elements[i]
		if world[i].Ref != ref || model.Source[e.Start:e.End] != world[i].Body || !strings.HasPrefix(e.Key, strings.SplitN(ref, "#", 2)[0]) {
			t.Fatalf("reference %d: model=%+v world=%+v want=%s", i, e, world[i], ref)
		}
	}
	if got := codemodel.MangleBodyPredicates(world[3].Body); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("dependencies = %v", got)
	}
}
