package mangle

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestLSPStatementEditMatchesFreshIndex(t *testing.T) {
	const baseline = `Package sample!
Use library!
Decl graph.edge(X) descr [doc("😀 edge(fake)")].
Decl graph.edge(X,Y).
Decl place(X).
graph.edge(/one).
reach(X) :- place("😀 edge(fake)"), graph.edge(X). # graph.edge(fake)
reach(X,Y) :- graph.edge(X,Y).
Decl tail(X).
`
	const uri = "file:///statement-nav.mg"
	const peerURI = "file:///peer-nav.mg"
	const peer = "Decl graph.edge(X).\ngraph.edge(/peer).\n"
	fixtures := []struct {
		name, before, after string
		reuse               bool
	}{
		{"rule head", "reach(X) :-", "fetch_longer(X) :-", true},
		{"rule body with homonym", "graph.edge(X). #", "other.edge(X). #", true},
		{"quoted lookalike", "place(\"😀 edge(fake)\")", "place(\"😀 other(fake)\")", true},
		{"inline comment", "# graph.edge(fake)\nreach", "# graph.edge(changed)\nreach", true},
		{"declaration hover", "😀 edge(fake)", "😀 edge(changed)", true},
		{"interleaved declaration", "Decl tail(X).", "Decl ending(X) descr [doc(\"tail\")].", true},
		{"multiline new width and columns", "place(\"😀 edge(fake)\"), graph.edge(X).", "place(\n    \"😀 long lookalike edge(fake)\"),\n   graph.edge(X).", true},
		{"duplicate rule name", "reach(X) :-", "graph.edge(X) :-", true},
		{"multiple tokens one rule", "reach(X) :- place", "other(X) :- graph.edge", true},
		{"invalid predicate", "reach(X) :-", "Reach(X) :-", false},
		{"truncated edit", "reach(X,Y) :- graph.edge(X,Y).\n", "reach(X,Y) :- graph.edge(", false},
		{"multiple statements", "graph.edge(/one).\nreach(X) :-", "graph.edge(/two).\nfetch(X) :-", false},
		{"package change", "Package sample!", "Package changed!", false},
		{"insert use before rule", "reach(X) :-", "Use other!\nreach(X) :-", false},
		{"declaration moved after clause", "Decl place(X).\ngraph.edge(/one).", "graph.edge(/one).\nDecl place(X).", false},
		{"clause becomes declaration", "graph.edge(/one).", "Decl graph.edge(One).", false},
	}
	for _, format := range []struct{ name, ending string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		for _, tc := range fixtures {
			t.Run(format.name+"/"+tc.name, func(t *testing.T) {
				edited := strings.Replace(baseline, tc.before, tc.after, 1)
				if edited == baseline {
					t.Fatal("fixture must change")
				}
				before := strings.ReplaceAll(baseline, "\n", format.ending)
				after := strings.ReplaceAll(edited, "\n", format.ending)
				incremental := NewLSPServer(nil)
				incremental.OpenDocument(uri, before, 1)
				prior := incremental.documents[uri].parsed
				if prior == nil {
					t.Fatal("valid fixture did not establish an eligible parse")
				}
				incremental.OpenDocument(peerURI, peer, 1)
				incremental.OpenDocument(uri, after, 2)
				current := incremental.documents[uri].parsed
				if reused := len(current) != 0 && &current[0] == &prior[0]; reused != tc.reuse {
					t.Fatalf("statement reuse = %v, want %v", reused, tc.reuse)
				}

				fresh := NewLSPServer(nil)
				fresh.OpenDocument(peerURI, peer, 1)
				fresh.OpenDocument(uri, after, 2)
				assertLSPPublicResultsEqual(t, incremental, fresh, uri, after)
				assertLSPPublicResultsEqual(t, incremental, fresh, peerURI, peer)
			})
		}
	}
}

func assertLSPPublicResultsEqual(t *testing.T, got, want *LSPServer, uri, content string) {
	t.Helper()
	if a, b := got.GetDiagnostics(uri), want.GetDiagnostics(uri); !slices.Equal(a, b) {
		t.Fatalf("diagnostics = %+v, fresh = %+v", a, b)
	}
	for i, line := range strings.Split(content, "\n") {
		for col := 0; col <= len(line); col++ {
			lineNo := i + 1
			if a, b := got.GoToDefinition(uri, lineNo, col), want.GoToDefinition(uri, lineNo, col); !slices.Equal(a, b) {
				t.Fatalf("definition at %d:%d = %+v, fresh = %+v", lineNo, col, a, b)
			}
			for _, includeDeclaration := range []bool{false, true} {
				if a, b := got.FindReferences(uri, lineNo, col, includeDeclaration), want.FindReferences(uri, lineNo, col, includeDeclaration); !slices.Equal(a, b) {
					t.Fatalf("references at %d:%d = %+v, fresh = %+v", lineNo, col, a, b)
				}
			}
			if a, b := got.GetHover(uri, lineNo, col), want.GetHover(uri, lineNo, col); a != b {
				t.Fatalf("hover at %d:%d = %q, fresh = %q", lineNo, col, a, b)
			}
			a, b := got.GetCompletions(uri, lineNo, col), want.GetCompletions(uri, lineNo, col)
			sort.Slice(a, func(i, j int) bool { return a[i].Label < a[j].Label })
			sort.Slice(b, func(i, j int) bool { return b[i].Label < b[j].Label })
			if !slices.Equal(a, b) {
				t.Fatalf("completions at %d:%d = %+v, fresh = %+v", lineNo, col, a, b)
			}
		}
	}
}
