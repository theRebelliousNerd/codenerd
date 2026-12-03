package atomjudge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"codenerd/internal/config"
	"codenerd/internal/prompt"
	"codenerd/internal/typesafe"
)

// readings answers the atomicity questions with fixed Score positions and
// covers probabilities.
func readings(known, concerns, padding, covers float64) *fakeAsker {
	return &fakeAsker{answer: func(name string, question typesafe.Question) string {
		score := func(v float64) string {
			legend := map[string]any{}
			probabilities := map[string]float64{}
			for i, criterion := range question.(typesafe.Score).Criteria {
				level := strconv.Itoa(i)
				legend[level] = criterion
				probabilities[level] = math.Max(0, 1-math.Abs(float64(i)-v))
			}
			b, _ := json.Marshal(map[string]any{
				"type": "score", "score": v, "confidence": 0.5,
				"legend": legend, "probabilities": probabilities,
			})
			return string(b)
		}
		switch {
		case name == QuestionKnown:
			return score(known)
		case name == QuestionConcerns:
			return score(concerns)
		case name == QuestionPadding:
			return score(padding)
		case strings.HasPrefix(name, questionCovers):
			return fmt.Sprintf(`{"type":"noul","noul":%g}`, covers)
		}
		return `{}`
	}}
}

func coder(id, content string) *prompt.PromptAtom {
	a := atom(id, content)
	a.ShardTypes = []string{"/coder"}
	return a
}

func TestAdmission_TruthTable(t *testing.T) {
	existing := []*prompt.PromptAtom{coder("existing/wrap", "Wrap returned errors with %w so callers can inspect them.")}
	cand := coder("cand/wrap", "Wrap errors with %w when returning them so callers can use errors.Is.")
	cases := []struct {
		name                             string
		known, concerns, padding, covers float64
		want                             string
	}{
		{"clean atom", 1.0, 0.4, 0.5, 0.1, Admitted},
		{"covered by a reaching atom", 1.0, 0.4, 0.5, 0.9, Duplicate},
		{"three to five instructions", 1.0, 1.6, 0.5, 0.1, SeveralConcerns},
		{"two instructions admit", 1.0, 1.2, 0.5, 0.1, Admitted},
		{"all of it known", 3.7, 0.4, 0.5, 0.1, KnownByDefault},
		{"most of it known admits", 3.2, 0.4, 0.5, 0.1, Admitted},
		{"half padding", 1.0, 0.4, 2.6, 0.1, Padding},
		{"unsettled covers admits", 1.0, 0.4, 0.5, 0.5, Admitted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := Admission{Asker: readings(c.known, c.concerns, c.padding, c.covers), MaxChars: 1500, Yes: 0.7, Compare: 3}
			v, err := a.Check(context.Background(), cand, existing)
			if err != nil {
				t.Fatal(err)
			}
			if v.Decision != c.want {
				t.Fatalf("decision %s, want %s", v, c.want)
			}
			if v.Admit() != (c.want == Admitted) {
				t.Fatalf("Admit() = %v for %s", v.Admit(), v)
			}
		})
	}
}

// An existing atom scoped narrower than the candidate never makes it a
// duplicate: the candidate reaches calls the existing atom does not.
func TestAdmission_NarrowerExistingAtomIsNotADuplicate(t *testing.T) {
	existing := coder("existing/wrap", "Wrap returned errors with %w.")
	existing.Languages = []string{"/go"}
	cand := coder("cand/wrap", "Wrap returned errors with %w.")
	cand.Languages = []string{"/go", "/rust"}
	a := Admission{Asker: readings(1, 0.3, 0.3, 0.95), MaxChars: 1500, Yes: 0.7, Compare: 3}
	v, err := a.Check(context.Background(), cand, []*prompt.PromptAtom{existing})
	if err != nil {
		t.Fatal(err)
	}
	if v.Decision != Admitted {
		t.Fatalf("decision %s, want admitted", v)
	}
	if !Reaches(cand, existing) {
		t.Fatal("the wider atom must reach the narrower atom's calls")
	}
}

func TestAdmission_ShortlistOnlyCountsReachingLexicalMatches(t *testing.T) {
	candidate := coder("candidate", "wrap returned errors")
	candidate.Languages = []string{"go", "rust"}
	narrow := coder("narrow", candidate.Content)
	weak := coder("weak", "wrap failures")
	weak.Languages = nil
	disjoint := coder("disjoint", "validate individual facts")
	disjoint.Languages = nil
	asker := readings(1, 0.3, 0.3, 0.95)
	admission := Admission{Asker: asker, MaxChars: 1500, Yes: 0.7, Compare: 1}
	verdict, err := admission.Check(t.Context(), candidate, []*prompt.PromptAtom{narrow, disjoint, weak})
	if err != nil || verdict.Decision != Duplicate || len(verdict.Atomicity.Covered) != 1 || verdict.Atomicity.Covered[weak.ID] != 0.95 {
		t.Fatalf("want only coverage from %q, got %+v, %v", weak.ID, verdict, err)
	}
}

func TestAdmission_ComparisonIdentity(t *testing.T) {
	candidate := coder("candidate", "wrap returned errors")
	candidate.Languages = []string{"go", "rust"}
	first := coder("same", candidate.Content)
	first.Languages = nil
	twin := *first
	twin.Languages = []string{"rust", "/go"}
	other := coder("other", "wrap failures")
	other.Languages = nil
	changed := *first
	changed.Content = "wrap errors differently"
	nonmatching := changed
	nonmatching.Languages = []string{"go"}
	zeroScore := *first
	zeroScore.Content = "validate individual facts"
	unselected := zeroScore
	unselected.ID = "unselected"
	unselectedRevision := unselected
	unselectedRevision.Content = "examine documentation"
	otherRevision := *other
	otherRevision.Content = "examine documentation"

	for _, test := range []struct {
		name     string
		pool     []*prompt.PromptAtom
		conflict bool
	}{
		{"same evidence", []*prompt.PromptAtom{first, &twin, other}, false},
		{"ineligible revision", []*prompt.PromptAtom{first, &nonmatching, other}, false},
		{"competing revision", []*prompt.PromptAtom{first, &changed, other}, true},
		{"higher ranked revision arrives later", []*prompt.PromptAtom{&changed, first, other}, true},
		{"zero-overlap revision", []*prompt.PromptAtom{first, &zeroScore, other}, true},
		{"unselected conflict", []*prompt.PromptAtom{first, other, &unselected, &unselectedRevision}, false},
		{"conflict enters on refill", []*prompt.PromptAtom{first, &twin, other, &otherRevision}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, limit := range []int{2, 20} {
				asker := readings(1, 0.3, 0.3, 0.1)
				admission := Admission{Asker: asker, MaxChars: 1500, Yes: 0.7, Compare: limit}
				verdict, err := admission.Check(t.Context(), candidate, test.pool)
				if err != nil {
					t.Fatal(err)
				}
				if test.conflict {
					if verdict.Decision != Unjudged || verdict.Atomicity != nil ||
						!strings.Contains(verdict.Reason, "ambiguous comparison atom ID") || len(asker.states) != 0 {
						t.Fatalf("limit %d: expected explicit ambiguity without asking Jev, got %+v", limit, verdict)
					}
					continue
				}
				if verdict.Decision != Admitted || len(verdict.Atomicity.Covered) != 2 || verdict.Atomicity.Covered[other.ID] != 0.1 ||
					len(asker.bodies) != 1 || len(asker.bodies[0]) != len(atomicityQuestions())+2 {
					t.Fatalf("limit %d: expected two distinct coverage readings, got %+v, questions %v", limit, verdict, asker.bodies)
				}
			}
		})
	}
}

func TestJudgeAtomicity_ComparisonIdentity(t *testing.T) {
	candidate := atom("candidate", "wrap returned errors")
	first := atom("same", "wrap errors")
	twin := *first
	changed := atom(first.ID, "report returned errors")
	second := atom("another", "wrap failures in a dedicated error type")

	asker := readings(1, 0.3, 0.3, 0.1)
	defaultAnswer := asker.answer
	asker.answer = func(name string, question typesafe.Question) string {
		if name == questionCovers+"1" {
			return `{"type":"noul","noul":0.9}`
		}
		return defaultAnswer(name, question)
	}
	reading, err := JudgeAtomicity(t.Context(), asker, candidate, []*prompt.PromptAtom{first, &twin, second})
	if err != nil || len(reading.Covered) != 2 || reading.Covered[first.ID] != 0.1 || reading.Covered[second.ID] != 0.9 ||
		len(asker.bodies) != 1 || len(asker.bodies[0]) != len(atomicityQuestions())+2 {
		t.Fatalf("expected one indexed coverage reading per ID, got %+v, %v", reading, err)
	}
	conflicting := []*prompt.PromptAtom{first, changed}
	if _, _, err := AtomicityRequest(candidate, conflicting); err == nil ||
		!strings.Contains(err.Error(), `ambiguous comparison atom ID "same"`) {
		t.Fatalf("expected ambiguous request identity, got %v", err)
	}
	if reading, err := JudgeAtomicity(t.Context(), asker, candidate, conflicting); err == nil || reading != nil || len(asker.states) != 1 {
		t.Fatalf("expected conflicting judgment to return before asking, got %+v, %v", reading, err)
	}
}

func TestAdmissionDoesNotRefuseGuidanceOutsideAnExistingAtomsReach(t *testing.T) {
	for _, tc := range []struct {
		name string
		pin  func(*prompt.PromptAtom)
	}{
		{"model", func(a *prompt.PromptAtom) { a.Models = []string{"/gpt_4o"} }},
		{"provider", func(a *prompt.PromptAtom) { a.Providers = []string{"/openai"} }},
		{"tool", func(a *prompt.PromptAtom) { a.RequiresTools = []string{"read_file", "edit_lines"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			existing := coder("existing/wrap", "Wrap returned errors with %w.")
			cand := coder("cand/wrap", "Wrap returned errors with %w.")
			tc.pin(existing)
			a := Admission{Asker: readings(1, 0.3, 0.3, 0.95), MaxChars: 1500, Yes: 0.7, Compare: 3}
			if v, err := a.Check(context.Background(), cand, []*prompt.PromptAtom{existing}); err != nil || v.Decision != Admitted {
				t.Fatalf("broader candidate decision %s, %v, want admitted", v, err)
			}
			tc.pin(cand)
			if v, err := a.Check(context.Background(), cand, []*prompt.PromptAtom{existing}); err != nil || v.Decision != Duplicate {
				t.Fatalf("matching candidate decision %s, %v, want duplicate", v, err)
			}
		})
	}
}

func TestAdmissionReservesComparisonBudgetForAtomsThatReachTheCandidate(t *testing.T) {
	cand := coder("cand/wrap", "Wrap returned errors with %w.")
	narrow := coder("narrow/wrap", cand.Content)
	narrow.RequiresTools = []string{"edit_lines"}
	wide := coder("wide/wrap", cand.Content+" Include the caller.")
	a := Admission{Asker: readings(1, 0.3, 0.3, 0.95), MaxChars: 1500, Yes: 0.7, Compare: 1}
	if v, err := a.Check(context.Background(), cand, []*prompt.PromptAtom{narrow, wide}); err != nil || v.Decision != Duplicate || !strings.Contains(v.Reason, wide.ID) {
		t.Fatalf("decision %s, %v, want the only reachable comparison to take the slot", v, err)
	}
}

// Size is code's check and runs before Jev is asked.
func TestAdmission_OversizeIsRefusedWithoutAsking(t *testing.T) {
	f := readings(0, 0, 0, 0)
	a := Admission{Asker: f, MaxChars: 10, Yes: 0.7}
	v, err := a.Check(context.Background(), coder("c", "far more than ten characters"), nil)
	if err != nil || v.Decision != Oversize || v.Admit() {
		t.Fatalf("verdict %s err %v", v, err)
	}
	if len(f.bodies) != 0 {
		t.Fatal("Jev was asked about an oversize atom")
	}
}

// A failed Jev call is never a "no": the atom is admitted as unjudged with
// the failure kept as its reason.
func TestAdmission_JevFailureAdmitsUnjudged(t *testing.T) {
	a := Admission{Asker: &fakeAsker{err: errors.New("503 upstream")}, MaxChars: 1500, Yes: 0.7}
	v, err := a.Check(context.Background(), coder("c", "Wrap errors."), nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.Decision != Unjudged || !v.Admit() || !strings.Contains(v.Reason, "503 upstream") {
		t.Fatalf("verdict %s", v)
	}
	off := Admission{MaxChars: 1500}
	if v, _ := off.Check(context.Background(), coder("c", "Wrap errors."), nil); v.Decision != Unjudged {
		t.Fatalf("Jev off: verdict %s", v)
	}
}

func TestAdmission_ConfigResolvesBoundThresholdAndSwitch(t *testing.T) {
	f := readings(0, 0, 0, 0)
	on := AdmissionFor(f, &config.TypeSafeConfig{JudgmentYesPercent: 80}, 1200, 3)
	if on.Asker == nil || on.Yes != 0.8 || on.MaxChars != 1200 {
		t.Fatalf("resolved %+v", on)
	}
	no := false
	off := AdmissionFor(f, &config.TypeSafeConfig{AtomChecks: &no}, 1200, 3)
	if off.Asker != nil {
		t.Fatal("atom_checks off must leave Jev out")
	}
	if _, err := (Admission{}).Check(context.Background(), coder("c", "x"), nil); err == nil {
		t.Fatal("a missing bound must be an error, not a default")
	}
}

func TestAtomicityRequest_ComparesByIndexWithTextOnly(t *testing.T) {
	cand := coder("cand", "Wrap errors with %w.")
	other := coder("lib/errors/wrap", "Use %w to wrap.")
	state, qs, err := AtomicityRequest(cand, []*prompt.PromptAtom{other})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := qs[questionCovers+"0"]; !ok {
		t.Fatalf("questions %v lack covers_0", qs)
	}
	if g := state["guidance"].(map[string]any); len(g) != 1 || g["text"] != cand.Content {
		t.Fatalf("guidance state carries more than the text: %v", g)
	}
	if _, ok := state["existing_0"]; !ok {
		t.Fatal("state lacks existing_0")
	}
}

func TestNearest_RanksLexicalNeighboursAndSkipsSelf(t *testing.T) {
	cand := atom("c", "wrap returned errors with fmt errorf and the w verb")
	near := atom("n", "wrap errors with fmt errorf w verb so callers inspect them")
	far := atom("f", "table driven tests name each case")
	got := Nearest(cand, []*prompt.PromptAtom{far, cand, near}, 2)
	if len(got) == 0 || got[0].ID != "n" {
		t.Fatalf("nearest %v", got)
	}
	for _, a := range got {
		if a.ID == "c" {
			t.Fatal("the candidate compared with itself")
		}
	}
}

func TestAdmission_VerdictAdmitAndString(t *testing.T) {
	for _, tc := range []struct {
		decision string
		admit    bool
	}{
		{Admitted, true},
		{Unjudged, true},
		{Oversize, false},
		{Duplicate, false},
		{SeveralConcerns, false},
		{KnownByDefault, false},
		{Padding, false},
	} {
		if got := (AdmissionVerdict{Decision: tc.decision}).Admit(); got != tc.admit {
			t.Fatalf("Admit() for %s = %v, want %v", tc.decision, got, tc.admit)
		}
	}
	if got := (AdmissionVerdict{Decision: Admitted}).String(); got != Admitted {
		t.Fatalf("String without reason = %q, want %q", got, Admitted)
	}
	if got := (AdmissionVerdict{Decision: Duplicate, Reason: "x covers it"}).String(); got != Duplicate+": x covers it" {
		t.Fatalf("String with reason = %q", got)
	}
}

func TestAdmission_CheckRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	if _, err := (Admission{MaxChars: 1500, Yes: 0.7}).Check(ctx, nil, nil); err == nil {
		t.Fatal("nil candidate must be an error")
	}
	if _, err := (Admission{MaxChars: 1500, Yes: 0.7, Asker: readings(1, 0.3, 0.3, 0.1)}).Check(ctx, coder("c", "   "), nil); err == nil {
		t.Fatal("blank content must be an error")
	}
	if _, err := (Admission{}).Check(ctx, coder("c", "x"), nil); err == nil {
		t.Fatal("missing MaxChars must be an error")
	}
	for _, yes := range []float64{0, -0.5, 1.5} {
		if _, err := (Admission{MaxChars: 1500, Yes: yes, Asker: readings(1, 0.3, 0.3, 0.1)}).Check(ctx, coder("c", "x"), nil); err == nil {
			t.Fatalf("Yes=%v must be an error", yes)
		}
	}
}

func TestAdmission_DuplicateOutranksContentRefusals(t *testing.T) {
	existing := []*prompt.PromptAtom{coder("existing/wrap", "Wrap returned errors with %w so callers can inspect them.")}
	cand := coder("cand/wrap", "Wrap errors with %w when returning them so callers can use errors.Is.")
	a := Admission{Asker: readings(3.9, 2.9, 2.9, 0.95), MaxChars: 1500, Yes: 0.7, Compare: 3}
	v, err := a.Check(context.Background(), cand, existing)
	if err != nil {
		t.Fatal(err)
	}
	if v.Decision != Duplicate {
		t.Fatalf("duplicate must outrank content refusals, got %s", v)
	}
	narrow := coder("existing/wrap", "Wrap returned errors with %w.")
	narrow.Languages = []string{"/go"}
	wide := coder("cand/wrap", "Wrap returned errors with %w.")
	wide.Languages = []string{"/go", "/rust"}
	a2 := Admission{Asker: readings(1, 2.9, 0.3, 0.95), MaxChars: 1500, Yes: 0.7, Compare: 3}
	v2, err := a2.Check(context.Background(), wide, []*prompt.PromptAtom{narrow})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Decision != SeveralConcerns {
		t.Fatalf("non-reaching cover must fall through to concerns, got %s", v2)
	}
}

func TestAdmission_CompareBoundZeroSkipsDuplicate(t *testing.T) {
	existing := []*prompt.PromptAtom{coder("existing/wrap", "Wrap returned errors with %w so callers can inspect them.")}
	cand := coder("cand/wrap", "Wrap errors with %w when returning them so callers can use errors.Is.")
	for _, compare := range []int{0, -5} {
		a := Admission{Asker: readings(1, 0.3, 0.3, 0.95), MaxChars: 1500, Yes: 0.7, Compare: compare}
		v, err := a.Check(context.Background(), cand, existing)
		if err != nil {
			t.Fatal(err)
		}
		if v.Decision != Admitted {
			t.Fatalf("Compare=%d must skip the duplicate check, got %s", compare, v)
		}
	}
}

func TestReaches_SelectorContainmentMatrix(t *testing.T) {
	base := func() *prompt.PromptAtom { return &prompt.PromptAtom{ID: "x", Content: "x"} }
	if !Reaches(base(), base()) {
		t.Fatal("two unconstrained atoms must reach each other")
	}
	narrow := base()
	narrow.Languages = []string{"/go"}
	if !Reaches(base(), narrow) {
		t.Fatal("an unconstrained existing atom must reach a constrained candidate")
	}
	if Reaches(narrow, base()) {
		t.Fatal("a constrained existing atom must not reach an unconstrained candidate")
	}
	goOnly := base()
	goOnly.Languages = []string{"/go"}
	goRust := base()
	goRust.Languages = []string{"/go", "/rust"}
	if !Reaches(goRust, goOnly) {
		t.Fatal("a broader existing atom must reach a narrower candidate")
	}
	if Reaches(goOnly, goRust) {
		t.Fatal("a narrower existing atom must not reach a broader candidate")
	}
	slash, plain := base(), base()
	slash.Languages = []string{"/go"}
	plain.Languages = []string{"go"}
	if !Reaches(slash, plain) || !Reaches(plain, slash) {
		t.Fatal("selector comparison must ignore a leading slash")
	}
	other := base()
	other.Languages = []string{"/rust"}
	if Reaches(goOnly, other) {
		t.Fatal("disjoint languages must not reach")
	}
	multiE, multiC := base(), base()
	multiE.ShardTypes = []string{"/coder"}
	multiE.Languages = []string{"/go"}
	multiC.ShardTypes = []string{"/coder"}
	multiC.Languages = []string{"/rust"}
	if Reaches(multiE, multiC) {
		t.Fatal("one disjoint dimension must refuse reachability even when another matches")
	}
}

func TestNearest_SkipsUnusableAndOrdersTies(t *testing.T) {
	cand := atom("c", "wrap returned errors with fmt errorf and the w verb")
	if got := Nearest(cand, []*prompt.PromptAtom{atom("n", "wrap errors")}, 0); got != nil {
		t.Fatalf("k=0 must return nil, got %v", got)
	}
	if got := Nearest(cand, nil, 3); got != nil {
		t.Fatalf("empty pool must return nil, got %v", got)
	}
	near := atom("n", "wrap errors with fmt errorf w verb so callers inspect them")
	far := atom("f", "table driven tests name each case")
	blank := atom("blank", "   ")
	got := Nearest(cand, []*prompt.PromptAtom{nil, far, cand, blank, near}, 3)
	if len(got) != 1 || got[0].ID != "n" {
		ids := []string{}
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		t.Fatalf("unusable and disjoint atoms must be skipped, got %v", ids)
	}
	twinA := atom("a", "wrap errors with fmt errorf w verb")
	twinB := atom("b", "wrap errors with fmt errorf w verb")
	tied := Nearest(cand, []*prompt.PromptAtom{twinB, twinA}, 2)
	if len(tied) != 2 || tied[0].ID != "a" || tied[1].ID != "b" {
		t.Fatalf("equal similarity must order by ID, got %v", tied)
	}
	wide := Nearest(cand, []*prompt.PromptAtom{near, far}, 10)
	if len(wide) != 1 {
		t.Fatalf("k above the pool must return only usable atoms, got %d", len(wide))
	}
}

func TestNearestLevel_ClampsToEnds(t *testing.T) {
	if got := nearestLevel(KnownLevels, -5); got != KnownLevels[0] {
		t.Fatalf("low clamp = %q", got)
	}
	if got := nearestLevel(KnownLevels, 99); got != KnownLevels[len(KnownLevels)-1] {
		t.Fatalf("high clamp = %q", got)
	}
	if got := nearestLevel(ConcernLevels, 1.6); got != ConcernLevels[2] {
		t.Fatalf("1.6 rounds to level 2 = %q, got %q", ConcernLevels[2], got)
	}
}

func TestCosineAndWordVector_Basics(t *testing.T) {
	if got := cosine(wordVector("wrap errors"), wordVector("wrap errors")); got != 1 {
		t.Fatalf("identical vectors must have cosine 1, got %v", got)
	}
	if got := cosine(wordVector("wrap errors carefully"), wordVector("table driven tests")); got != 0 {
		t.Fatalf("disjoint vectors must have cosine 0, got %v", got)
	}
	if got := cosine(map[string]float64{}, wordVector("wrap errors")); got != 0 {
		t.Fatalf("empty vector must have cosine 0, got %v", got)
	}
	v := wordVector("Wrap WRAP a an of wrap_error 123")
	if v["wrap"] != 2 || v["wrap_error"] != 1 {
		t.Fatalf("vectors lowercase and keep underscores, drop short words: %v", v)
	}
	if _, ok := v["a"]; ok {
		t.Fatalf("words shorter than three letters must be dropped: %v", v)
	}
}

// nearestFullSort is the reference order from the previous shortlist.
func nearestFullSort(candidate *prompt.PromptAtom, existing []*prompt.PromptAtom, k int) []*prompt.PromptAtom {
	if k <= 0 || len(existing) == 0 {
		return nil
	}
	type scored struct {
		atom *prompt.PromptAtom
		sim  float64
	}
	wordVector := func(text string) map[string]float64 {
		vector := map[string]float64{}
		for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
		}) {
			if len(word) >= 3 {
				vector[word]++
			}
		}
		return vector
	}
	vector := wordVector(candidate.Content)
	all := make([]scored, 0, len(existing))
	for _, e := range existing {
		if e == nil || e.ID == candidate.ID || strings.TrimSpace(e.Content) == "" {
			continue
		}
		if score := cosine(vector, wordVector(e.Content)); score > 0 {
			all = append(all, scored{e, score})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].sim != all[j].sim {
			return all[i].sim > all[j].sim
		}
		return all[i].atom.ID < all[j].atom.ID
	})
	out := make([]*prompt.PromptAtom, 0, min(k, len(all)))
	for _, entry := range all[:min(k, len(all))] {
		out = append(out, entry.atom)
	}
	return out
}

func TestNearest_MatchesFullSort(t *testing.T) {
	candidate := atom("candidate", "wrap errors errors and retry café_µ 91１２")
	first := atom("same", "wrap errors retry")
	second := atom("same", "ERRORS Retry Wrap")
	rng := rand.New(rand.NewSource(91))
	for _, size := range []int{0, 7, 64, 257} {
		existing := []*prompt.PromptAtom{first, second, candidate, nil, atom("blank", " "), atom("zero", "xyz")}
		for i := 0; i < size; i++ {
			text := []string{"retry once", "wrap errors", "xyz", "wrap errors errors and retry", "Café_µ,91１２! retry"}[rng.Intn(5)]
			existing = append(existing, atom(strconv.Itoa(rng.Intn(16)), text))
		}
		for _, k := range []int{-1, 0, 1, 2, 3, 16, 17, 50, len(existing), len(existing) + 2} {
			got, want := Nearest(candidate, existing, k), nearestFullSort(candidate, existing, k)
			if (got == nil) != (want == nil) || !slices.Equal(got, want) {
				t.Fatalf("pool size %d, k %d: shortlist differs from full sort", len(existing), k)
			}
		}
	}
}

func BenchmarkNearestShortlist(b *testing.B) {
	candidate := atom("candidate", "wrap returned errors with fmt errorf so callers can use errors.Is for control flow or recovery")
	for _, size := range []int{32, 1024, 8192} {
		pool := make([]*prompt.PromptAtom, size)
		for i := range pool {
			topic := []string{"retry after recovery", "wrap returned errors", "caller inspects errors", "validate individual facts"}[i%4]
			pool[i] = atom(fmt.Sprintf("%06d", size-i), topic)
		}
		for _, run := range []struct {
			name string
			rank func(*prompt.PromptAtom, []*prompt.PromptAtom, int) []*prompt.PromptAtom
		}{
			{"full_sort", nearestFullSort},
			{"shortlist", Nearest},
		} {
			b.Run(fmt.Sprintf("%d/%s", size, run.name), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					run.rank(candidate, pool, 3)
				}
			})
		}
	}
}

type admissionBenchmarkAsker struct {
	response *typesafe.Response
}

func (a admissionBenchmarkAsker) Ask(context.Context, any, map[string]typesafe.Question) (*typesafe.Response, error) {
	return a.response, nil
}

func BenchmarkAdmissionShortlist(b *testing.B) {
	candidate := atom("candidate", "wrap returned errors with fmt errorf so callers can use errors.Is for recovery")
	for _, size := range []int{32, 1024} {
		for _, mixed := range []bool{false, true} {
			pool := make([]*prompt.PromptAtom, size)
			for i := range pool {
				topic := []string{"retry after recovery", "wrap returned errors", "caller inspects errors", "validate individual facts"}[i%4]
				pool[i] = atom(fmt.Sprintf("%06d", size-i), topic)
				if mixed && i%3 != 0 {
					pool[i].Languages = []string{"/rust"}
				}
			}
			state, questions, err := AtomicityRequest(candidate, pool[:3])
			if err != nil {
				b.Fatal(err)
			}
			response, err := readings(1, 0.3, 0.3, 0.1).Ask(b.Context(), state, questions)
			if err != nil {
				b.Fatal(err)
			}
			admission := Admission{Asker: admissionBenchmarkAsker{response}, MaxChars: 1500, Yes: 0.7, Compare: 3}
			scope := "homogeneous"
			if mixed {
				scope = "mixed"
			}
			b.Run(fmt.Sprintf("%d/%s", size, scope), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if verdict, err := admission.Check(b.Context(), candidate, pool); err != nil || verdict.Decision != Admitted {
						b.Fatalf("unexpected admission verdict %s, %v", verdict, err)
					}
				}
			})
		}
	}
}
