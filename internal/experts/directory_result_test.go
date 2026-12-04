package experts

import (
	"slices"
	"testing"

	"codenerd/internal/types"
)

// repeatedFileRows returns duplicate and empty rows alongside the real kernel
// results. The public selection API also accepts alternate kernel adapters.
type repeatedFileRows struct{ types.Kernel }

func (k repeatedFileRows) Query(predicate string) ([]types.Fact, error) {
	rows, err := k.Kernel.Query(predicate)
	if err != nil || predicate != "expert_file" || len(rows) == 0 {
		return rows, err
	}
	extended := slices.Clone(rows)
	extended = append(extended, rows...)
	first := rows[0]
	return append(extended, types.Fact{Predicate: first.Predicate, Args: []any{first.Args[0], first.Args[1], ""}}), nil
}

func TestSelectDirectoryReturnsDistinctOrderedFilesPerExpert(t *testing.T) {
	k := rosterKernel(t)
	facts := []types.Fact{
		{Predicate: "file_dir", Args: []any{"src/z.mg", "src"}},
		{Predicate: "file_dir", Args: []any{"src/a.mg", "src"}},
		{Predicate: "file_dir", Args: []any{"src/a.go", "src"}},
		{Predicate: "file_dir", Args: []any{"other/b.mg", "other"}},
	}
	for _, path := range []string{"src/z.mg", "src/a.mg", "other/b.mg"} {
		facts = append(facts, types.Fact{Predicate: "file_topology", Args: []any{path, "hash", types.MangleAtom("/mangle"), int64(1), types.MangleAtom("/false")}})
	}
	facts = append(facts, types.Fact{Predicate: "dependency_link", Args: []any{"src/a.go", "pkg:github.com/charmbracelet/bubbletea", "github.com/charmbracelet/bubbletea"}})
	if err := k.AssertBatch(facts); err != nil {
		t.Fatal(err)
	}
	sel, err := Select(repeatedFileRows{k}, Task{Verb: "/fix", Targets: []string{"src"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sel.Agents(), []string{"bubbleteaexpert", "mangleexpert"}) ||
		!slices.Equal(sel.Needs[0].Files, []string{"src/a.go"}) ||
		!slices.Equal(sel.Needs[1].Files, []string{"src/a.mg", "src/z.mg"}) {
		t.Fatalf("directory expert selection produced %+v", sel.Needs)
	}
}
