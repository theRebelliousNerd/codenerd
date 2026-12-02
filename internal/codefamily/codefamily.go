// Package codefamily loads code family contracts: reviewed declarations that
// several independently located implementations share obligations
// (Docs/audits/codedom-governed-code-replication.md).
//
// A family is not a dependency and not a copy-sync rule. It says that when one
// member changes, every other member must be reconsidered for each shared
// requirement — edited, or explicitly decided to need no change. The kernel
// derives those obligations (policy/code_families.mg); this package only reads
// the operator's file and projects it as facts.
package codefamily

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"codenerd/internal/types"
)

// FileName is the contract file under .nerd.
const FileName = "code_families.json"

// SchemaVersion is the only version this loader accepts.
const SchemaVersion = 1

// Document is the on-disk contract file.
type Document struct {
	SchemaVersion int      `json:"schema_version"`
	Families      []Family `json:"families"`
}

// Family is one reviewed contract.
type Family struct {
	ID string `json:"family_id"`
	// Members are code_element refs: fn:<pkg>.<Name> for a Go function and
	// fn:<pkg>.<Type>.<Name> for a method, spelled from the package clause.
	Members []string `json:"members"`
	// SharedRequirements are what every member must keep satisfying; each is
	// one review obligation per peer when a member changes.
	SharedRequirements []string `json:"shared_requirements"`
	// AllowedDifferences are documented, not enforced: they tell the
	// reviewer what is meant to vary.
	AllowedDifferences []string `json:"allowed_differences,omitempty"`
}

// Load reads nerdDir/code_families.json. A missing file is no families, not an
// error: families are opt-in.
func Load(nerdDir string) ([]Family, error) {
	data, err := os.ReadFile(filepath.Join(nerdDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", FileName, err)
	}
	return Parse(data)
}

// Parse decodes and validates a contract file. Unknown fields are refused so a
// misspelled key cannot silently drop a requirement.
func Parse(data []byte) ([]Family, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc Document
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%s: unexpected trailing data", FileName)
		}
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	if err := checkJSONFields(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	if doc.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("%s: schema_version %d, want %d", FileName, doc.SchemaVersion, SchemaVersion)
	}
	if err := Validate(doc.Families); err != nil {
		return nil, err
	}
	return doc.Families, nil
}

// checkJSONFields walks the already syntactically validated document. The
// standard decoder otherwise accepts a repeated field and keeps the last one.
func checkJSONFields(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			canonical := strings.ToUpper(name)
			if seen[canonical] {
				return fmt.Errorf("duplicate JSON field %q", name)
			}
			seen[canonical] = true
			if err := checkJSONFields(dec); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for dec.More() {
			if err := checkJSONFields(dec); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

// Validate refuses a contract the kernel could not reason about soundly:
// duplicate or empty IDs, fewer than two members, duplicate members, and a
// family with no shared requirement (it would derive no obligation and so
// claim nothing).
func Validate(families []Family) error {
	var problems []string
	seen := map[string]bool{}
	for i, f := range families {
		id := strings.TrimSpace(f.ID)
		switch {
		case id == "":
			problems = append(problems, fmt.Sprintf("families[%d]: family_id is empty", i))
			continue
		case seen[id]:
			problems = append(problems, fmt.Sprintf("families[%d]: duplicate family_id %q", i, id))
		}
		seen[id] = true
		members := map[string]bool{}
		for _, m := range f.Members {
			m = strings.TrimSpace(m)
			if m == "" || members[m] {
				problems = append(problems, fmt.Sprintf("family %q: empty or duplicate member %q", id, m))
			}
			members[m] = true
		}
		if len(members) < 2 {
			problems = append(problems, fmt.Sprintf("family %q: needs at least two members", id))
		}
		if len(f.SharedRequirements) == 0 {
			problems = append(problems, fmt.Sprintf("family %q: no shared_requirements, so it would oblige nothing", id))
		}
		for _, r := range f.SharedRequirements {
			if strings.TrimSpace(r) == "" {
				problems = append(problems, fmt.Sprintf("family %q: empty shared requirement", id))
			}
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s: %s", FileName, strings.Join(problems, "; "))
	}
	return nil
}

// Facts projects families as code_family / code_family_member /
// code_family_requirement rows (policy/code_families.mg).
func Facts(families []Family) []types.Fact {
	var out []types.Fact
	for _, f := range families {
		id := types.MangleString(strings.TrimSpace(f.ID))
		out = append(out, types.Fact{Predicate: "code_family", Args: []any{id}})
		for _, m := range f.Members {
			out = append(out, types.Fact{Predicate: "code_family_member", Args: []any{id, types.MangleString(strings.TrimSpace(m))}})
		}
		for _, r := range f.SharedRequirements {
			out = append(out, types.Fact{Predicate: "code_family_requirement", Args: []any{id, types.MangleString(strings.TrimSpace(r))}})
		}
	}
	return out
}

// Predicates are the base predicates Facts produces, for retract-and-replace.
var Predicates = []string{"code_family", "code_family_member", "code_family_requirement", "code_family_member_unresolved"}

// Unresolved is a declared member that does not name exactly one element.
type Unresolved struct {
	Family string
	Ref    string
	Why    string
}

// Resolve checks every fn: member against refs, the workspace's Go function
// refs and the sites declaring each (world.StructureIndex.ElementRefs). A
// member that names nothing, or has several declaration sites, is
// returned rather than left to derive no obligation: a peer that cannot be
// found is a broken contract, not a peer that needs no review. Members of
// other kinds are not Go functions and are not checked here.
func Resolve(families []Family, refs map[string][]string) []Unresolved {
	var out []Unresolved
	for _, f := range families {
		for _, m := range f.Members {
			m = strings.TrimSpace(m)
			if !strings.HasPrefix(m, "fn:") {
				continue
			}
			switch sites := refs[m]; {
			case len(sites) == 0:
				out = append(out, Unresolved{Family: strings.TrimSpace(f.ID), Ref: m, Why: "names no Go function or method in the workspace"})
			case len(sites) > 1:
				files := make(map[string]struct{}, len(sites))
				for _, site := range sites {
					files[site] = struct{}{}
				}
				why := fmt.Sprintf("is ambiguous: %d files declare it", len(files))
				if len(sites) != len(files) {
					why = fmt.Sprintf("is ambiguous: %d declaration sites in %d file(s)", len(sites), len(files))
				}
				out = append(out, Unresolved{Family: strings.TrimSpace(f.ID), Ref: m, Why: why})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Family != out[j].Family {
			return out[i].Family < out[j].Family
		}
		return out[i].Ref < out[j].Ref
	})
	return out
}

// UnresolvedFacts projects Resolve's result as code_family_member_unresolved
// rows (policy/code_families.mg).
func UnresolvedFacts(unresolved []Unresolved) []types.Fact {
	out := make([]types.Fact, 0, len(unresolved))
	for _, u := range unresolved {
		out = append(out, types.Fact{Predicate: "code_family_member_unresolved", Args: []any{types.MangleString(u.Family), types.MangleString(u.Ref), types.MangleString(u.Why)}})
	}
	return out
}
