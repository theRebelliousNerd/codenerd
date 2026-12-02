package turnjudge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/typesafe"
)

// Reviewer findings checked against the code they cite (TypeSafe's citation
// check pattern): for each finding with a file and a line, Jev reads the lines
// around the citation and judges whether they show the problem the finding
// describes. A refuted finding is flagged for validation (review_suspect,
// policy/jev_evidence.mg); nothing is deleted or hidden on Jev's word.

// Finding is one reviewer finding with its citation.
type Finding struct {
	File    string
	Line    int
	Message string
}

// FindingVerdict is a finding with Jev's probability that the cited code
// shows its problem.
type FindingVerdict struct {
	Finding
	Probability float64
}

// FindingOptions are the check's tuning (typesafe.batch_size,
// typesafe.finding_context_lines): questions per request, and lines either
// side of a citation, enough for the statement and its surroundings.
type FindingOptions struct {
	BatchSize    int
	ContextLines int
}

// CheckFindings judges every finding that cites a readable file and line, in
// parallel batches. Findings without a usable citation are not judged. Any
// failed batch fails the check: a partial verdict never flags a review.
func CheckFindings(ctx context.Context, a Asker, workDir string, findings []Finding, opts FindingOptions) ([]FindingVerdict, error) {
	type item struct {
		f    Finding
		code string
	}
	var items []item
	sources := map[string]reviewSource{}
	citedPaths := map[string]string{}
	for _, f := range findings {
		if f.Line <= 0 || strings.TrimSpace(f.File) == "" || strings.TrimSpace(f.Message) == "" {
			continue
		}
		path, err := tools.ResolveWorkspacePath(ctx, workDir, f.File)
		if err != nil {
			continue
		}
		source, cached := sources[path]
		if !cached {
			source = citationSource(path)
			sources[path] = source
		}
		if code, ok := citedLines(source.lines, f.Line, opts.ContextLines); ok {
			citedPaths[f.File] = path
			items = append(items, item{f, code})
		}
	}
	parts, err := inBatches(items, opts.BatchSize, func(batch []item) ([]FindingVerdict, error) {
		questions := make(map[string]typesafe.Question, len(batch))
		for i, it := range batch {
			questions[fmt.Sprintf("finding_%d", i)] = findingQuestion(it.f, it.code)
		}
		resp, err := a.Ask(typesafe.WithOperation(ctx, OpReviewChecks), findingState, questions)
		if err != nil {
			return nil, err
		}
		out := make([]FindingVerdict, 0, len(batch))
		for i, it := range batch {
			p, err := resp.Noul(fmt.Sprintf("finding_%d", i))
			if err != nil {
				return nil, err
			}
			out = append(out, FindingVerdict{Finding: it.f, Probability: p})
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	checked := map[string]bool{}
	for file, path := range citedPaths {
		resolved, err := tools.ResolveWorkspacePath(ctx, workDir, file)
		if err != nil || resolved != path {
			return nil, fmt.Errorf("review citation %q changed during judgment", file)
		}
		if !checked[path] {
			data := readCitationSource(path)
			if len(data) == 0 || sha256.Sum256(data) != sources[path].hash {
				return nil, fmt.Errorf("review citation %q changed during judgment", file)
			}
			checked[path] = true
		}
	}
	var all []FindingVerdict
	for _, p := range parts {
		all = append(all, p...)
	}
	return all, nil
}

// findingState is what every question of a request shares; each finding and
// its code ride in its own question.
var findingState = map[string]any{
	"context": "Source code that a code review cites, each excerpt with the review finding that cites it and the line it cites.",
}

// findingQuestion asks one judgment: is the described problem in the cited
// code. Lines are numbered as in the file, and the cited line is stated.
func findingQuestion(f Finding, code string) typesafe.Question {
	return typesafe.Noul{
		Instructions: map[string]any{
			"question":   "Does `code` contain the problem that `finding` describes?",
			"finding":    f.Message,
			"file":       f.File,
			"cited_line": f.Line,
			"code":       code,
		},
		Criteria: &typesafe.NoulCriteria{
			True:  "The statement at or next to `cited_line` has the problem the finding describes.",
			False: "The statement at `cited_line` does something else, or already guards against what the finding says is missing.",
		},
	}
}

type reviewSource struct {
	lines []string
	hash  [sha256.Size]byte
}

func citationSource(path string) reviewSource {
	data := readCitationSource(path)
	if len(data) == 0 || !utf8.Valid(data) {
		return reviewSource{}
	}
	text := string(data)
	if strings.IndexByte(text, 0) >= 0 {
		return reviewSource{}
	}
	return reviewSource{lines: strings.Split(strings.TrimSuffix(text, "\n"), "\n"), hash: sha256.Sum256(data)}
}

func readCitationSource(path string) []byte {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

// citedLines returns the lines around line in file, numbered as in the file.
func citedLines(lines []string, line, around int) (string, bool) {
	if line <= 0 || line > len(lines) {
		return "", false
	}
	around = max(around, 0)
	from := line - min(line-1, around)
	to := line + min(len(lines)-line, around)
	var b strings.Builder
	for n := from; n <= to; n++ {
		fmt.Fprintf(&b, "%d: %s\n", n, lines[n-1])
	}
	return b.String(), true
}

func (f Finding) claimID() string {
	hash := sha256.Sum256([]byte(f.Message))
	return hex.EncodeToString(hash[:])
}

// FindingFacts projects verdicts as review_finding_claim_check(ReviewID,
// File, Line, Claim, Percent) for policy/jev_evidence.mg.
func FindingFacts(reviewID string, verdicts []FindingVerdict) []types.Fact {
	out := make([]types.Fact, 0, len(verdicts))
	for _, v := range verdicts {
		out = append(out, types.Fact{Predicate: "review_finding_claim_check", Args: []any{
			types.MangleString(reviewID), types.MangleString(v.File), int64(v.Line), types.MangleString(v.claimID()), types.PercentFromRatio(v.Probability),
		}})
	}
	return out
}

// Refuted returns the verdicts the kernel derives as refuted for reviewID
// (review_finding_claim_refuted, policy/jev_evidence.mg). The kernel applies the
// threshold; this only joins its rows back to the findings.
func Refuted(k Querier, reviewID string, verdicts []FindingVerdict) ([]FindingVerdict, error) {
	rows, err := k.Query("review_finding_claim_refuted")
	if err != nil {
		return nil, err
	}
	type key struct {
		file  string
		line  int64
		claim string
	}
	refuted := map[key]bool{}
	for _, r := range rows {
		if len(r.Args) != 4 || types.ExtractString(r.Args[0]) != reviewID {
			continue
		}
		line, _ := types.ExtractInt64(r.Args[2])
		refuted[key{types.ExtractString(r.Args[1]), line, types.ExtractString(r.Args[3])}] = true
	}
	var out []FindingVerdict
	for _, v := range verdicts {
		if refuted[key{v.File, int64(v.Line), v.claimID()}] {
			out = append(out, v)
		}
	}
	return out, nil
}

// Querier is the kernel read Refuted needs.
type Querier interface {
	Query(predicate string) ([]types.Fact, error)
}
