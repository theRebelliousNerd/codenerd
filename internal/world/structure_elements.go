package world

import (
	"context"
	"fmt"
	"sort"

	"codenerd/internal/world/codemodel"
)

// ElementRefs maps every Go function and method to the code_element ref a
// session's turn_changed_element names for it (fn:<pkg>.<Name> or
// fn:<pkg>.<Recv>.<Name>, spelled from the package clause), and to the files
// that declare that ref. Repeated file paths mean repeated declaration sites.
// Each runtime ref needs exactly one site even if the element model uses
// per-file ordinal suffixes to give both declarations display addresses.
func (s *StructureIndex) ElementRefs(ctx context.Context) (map[string][]string, StructureStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, err := s.refreshLocked(ctx)
	if err != nil {
		return nil, stats, err
	}
	out := make(map[string][]string)
	if hidden := s.secretFiles[codemodel.LangGo]; hidden > 0 {
		stats.Deficits = append(stats.Deficits, StructDeficit{
			Path: "(execution.secret_paths)", Reason: fmt.Sprintf("%d Go file(s) excluded from observation", hidden),
		})
	}
	for canonical, f := range s.files {
		if f.lang != codemodel.LangGo {
			continue
		}
		if !f.parsed {
			stats.Deficits = append(stats.Deficits, StructDeficit{Path: canonical, Reason: "Go declarations not completely parsed"})
		}
		for _, sym := range f.symbols {
			if sym.Kind != string(codemodel.KindFunction) && sym.Kind != string(codemodel.KindMethod) {
				continue
			}
			ref := "fn:" + sym.pkg + "."
			if sym.receiver != "" {
				ref += sym.receiver + "."
			}
			ref += sym.name
			out[ref] = append(out[ref], canonical)
		}
	}
	for _, sites := range out {
		sort.Strings(sites)
	}
	return out, stats, nil
}
