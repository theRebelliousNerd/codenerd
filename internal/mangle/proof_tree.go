package mangle

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/provenance"
)

// DerivationNode represents a node in the proof tree.
type DerivationNode struct {
	ID        string            // Unique node ID
	ParentID  string            // Parent node ID (empty for root)
	Fact      Fact              // The ground atom
	FactText  string            // Canonical, typed spelling when available
	RuleName  string            // Head predicate of the rule that fired
	RuleText  string            // Exact recorded rule when available
	Partial   bool              // Some proof evidence was unavailable or truncated
	Note      string            // Optional explanation of missing evidence
	Source    DerivationSource  // Base fact, derivation, absence or unknown
	Children  []*DerivationNode // Child nodes (premises)
	Depth     int               // Depth in the tree
	Timestamp time.Time         // When this node was created
}

// DerivationSource indicates whether a fact came from EDB or IDB.
type DerivationSource string

const (
	SourceEDB     DerivationSource = "EDB" // Extensional - base facts
	SourceIDB     DerivationSource = "IDB" // Intensional - derived by rules
	SourceAbsence DerivationSource = "ABSENCE"
	SourceUnknown DerivationSource = "UNKNOWN"
)

// DerivationTrace represents ground query results and their recorded evidence.
type DerivationTrace struct {
	Query      string            // Original query
	RootNodes  []*DerivationNode // Top-level derivation nodes
	AllNodes   []*DerivationNode // All nodes in the tree (flat list)
	Duration   time.Duration     // Time to compute
	Timestamp  time.Time         // When the trace was created
	TotalFacts int               // Number of matching ground facts
}

// ProofTreeTracer records proofs on demand and caches recent queries for one
// immutable engine revision.
type ProofTreeTracer struct {
	mu         sync.Mutex
	engine     *Engine
	traces     map[string]*DerivationTrace
	traceOrder []string
	maxCache   int
	revision   uint64
}

func NewProofTreeTracer(engine *Engine) *ProofTreeTracer {
	return &ProofTreeTracer{engine: engine, traces: make(map[string]*DerivationTrace), maxCache: 100}
}

// IndexRules is retained for callers of the legacy tracer. The proof snapshot
// uses the analyzed program's current rule index on demand.
func (t *ProofTreeTracer) IndexRules() {}

// TraceQuery records the dependency closure of the query on a private store.
// It never attributes a row to a rule without recorded evidence.
// A returned trace may be shared with the cache and must be treated as read-only.
func (t *ProofTreeTracer) TraceQuery(ctx context.Context, query string) (*DerivationTrace, error) {
	if t == nil || t.engine == nil {
		return nil, fmt.Errorf("mangle: TraceQuery on nil tracer or engine")
	}
	if _, ok := ctx.Deadline(); !ok {
		timeout := t.engine.config.QueryTimeout
		if timeout <= 0 {
			timeout = 5
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	start := time.Now()
	t.engine.mu.RLock()
	revision := t.engine.proofRevision
	t.mu.Lock()
	t.engine.mu.RUnlock()
	if revision != t.revision {
		clear(t.traces)
		t.traceOrder = t.traceOrder[:0]
		t.revision = revision
	}
	cached := t.traces[query]
	t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cached != nil {
		return cached, nil
	}
	shape, err := parseQueryShapeContext(ctx, query)
	if err != nil {
		return nil, err
	}
	snapshot, err := t.engine.proofSnapshot(ctx, shape.atom)
	if err != nil {
		return nil, err
	}
	trace := &DerivationTrace{Query: query, Timestamp: start}
	if err := snapshot.trace(ctx, shape.atom, trace); err != nil {
		return nil, err
	}
	trace.Duration = time.Since(start)
	t.mu.Lock()
	defer t.mu.Unlock()
	if snapshot.revision != t.revision || t.maxCache <= 0 {
		return trace, nil
	}
	if cached := t.traces[query]; cached != nil {
		return cached, nil
	}
	if len(t.traces) >= t.maxCache {
		delete(t.traces, t.traceOrder[0])
		t.traceOrder = t.traceOrder[1:]
	}
	t.traces[query] = trace
	t.traceOrder = append(t.traceOrder, query)
	return trace, nil
}

const maxProofDepth = 10
const maxProofNodesPerRoot = 4096

// AppendRecordedProof copies a recorded proof DAG into the read-facing trace.
// isBase confirms asserted or program facts because the recorder also uses
// EDB-shaped leaves for stored rows for which it has no firing event.
func AppendRecordedProof(trace *DerivationTrace, proof *provenance.ProofNode, isBase func(ast.Atom) bool) {
	limit := len(trace.AllNodes) + maxProofNodesPerRoot
	var copyNode func(*provenance.ProofNode, string, int) *DerivationNode
	copyNode = func(proof *provenance.ProofNode, parent string, depth int) *DerivationNode {
		node := &DerivationNode{
			ID:        fmt.Sprintf("node_%d", len(trace.AllNodes)+1),
			ParentID:  parent,
			Fact:      traceFact(proof.Fact),
			FactText:  TraceFactText(proof.Fact),
			Depth:     depth,
			Timestamp: trace.Timestamp,
			Partial:   proof.Partial,
		}
		switch {
		case proof.Kind == provenance.KindAbsence:
			node.Source = SourceAbsence
		case proof.Rule != nil:
			node.Source = SourceIDB
			node.RuleName = proof.Rule.Head.Predicate.Symbol
			node.RuleText = proof.Rule.String()
			node.Partial = node.Partial || proof.Rule.HeadTime != nil
			if proof.Kind == provenance.KindLetRow || proof.Kind == provenance.KindDoAggregate {
				// Transforms do not record grounded negation or temporal witnesses.
				// The do recorder also retains only the first positive atom of a row.
				positive := 0
				for _, premise := range proof.Rule.Premises {
					switch premise.(type) {
					case ast.Atom:
						positive++
					case ast.NegAtom, ast.TemporalAtom, ast.TemporalLiteral:
						node.Partial = true
					}
				}
				node.Partial = node.Partial || (proof.Kind == provenance.KindDoAggregate && positive > 1)
			}
		case proof.Partial && strings.HasPrefix(proof.ID, "/proof/partial/"):
			node.Source = SourceUnknown
			node.Note = "chain continues past depth limit"
		case !proof.Partial && isBase(proof.Fact):
			node.Source = SourceEDB
		default:
			node.Source = SourceUnknown
			node.Partial = true
		}
		trace.AllNodes = append(trace.AllNodes, node)
		for _, premise := range proof.Premises {
			if premise == nil || len(trace.AllNodes) >= limit {
				node.Partial = true
				continue
			}
			child := copyNode(premise, node.ID, depth+1)
			node.Children = append(node.Children, child)
			node.Partial = node.Partial || child.Partial
		}
		return node
	}
	trace.RootNodes = append(trace.RootNodes, copyNode(proof, "", 0))
	trace.TotalFacts = len(trace.RootNodes)
}

func traceFact(atom ast.Atom) Fact {
	fact := Fact{Predicate: atom.Predicate.Symbol, Args: make([]any, len(atom.Args))}
	for i, arg := range atom.Args {
		fact.Args[i] = convertBaseTermToInterface(arg)
	}
	return fact
}

// TraceFactText renders a trace atom, preserving the decimal mark on float arguments.
func TraceFactText(atom ast.Atom) string {
	var text strings.Builder
	text.WriteString(atom.Predicate.Symbol)
	text.WriteByte('(')
	for i, arg := range atom.Args {
		if i > 0 {
			text.WriteByte(',')
		}
		value := arg.String()
		text.WriteString(value)
		if c, ok := arg.(ast.Constant); ok && c.Type == ast.Float64Type && len(value) > 0 {
			last := value[len(value)-1]
			if last >= '0' && last <= '9' && !strings.ContainsRune(value, '.') {
				text.WriteString(".0")
			}
		}
	}
	text.WriteString(").")
	return text.String()
}

// ============================================================================
// Proof Tree Rendering
// ============================================================================

// RenderASCII renders a proof tree as ASCII art.
func (trace *DerivationTrace) RenderASCII() string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("Query: %s\n", trace.Query))
	sb.WriteString(fmt.Sprintf("Duration: %v\n", trace.Duration))
	sb.WriteString(strings.Repeat("=", 60) + "\n")

	for i, root := range trace.RootNodes {
		sb.WriteString(fmt.Sprintf("\nDerivation %d:\n", i+1))
		renderNodeASCII(&sb, root, "", true)
	}

	return sb.String()
}

func renderNodeASCII(sb *strings.Builder, node *DerivationNode, prefix string, isLast bool) {
	// Draw connector
	connector := "├── "
	if isLast {
		connector = "└── "
	}

	sourceIndicator := string(node.Source)
	if node.Source == SourceIDB {
		sourceIndicator += ":" + node.RuleName
	}
	if node.Partial {
		sourceIndicator += ", partial"
	}
	if node.Note != "" {
		sourceIndicator += " (" + node.Note + ")"
	}

	fact := node.factDisplay()
	if node.Source == SourceAbsence {
		fact = "not " + fact
	}
	sb.WriteString(fmt.Sprintf("%s%s%s [%s]\n", prefix, connector, fact, sourceIndicator))

	// Prepare prefix for children
	childPrefix := prefix
	if isLast {
		childPrefix += "    "
	} else {
		childPrefix += "│   "
	}
	if node.RuleText != "" {
		sb.WriteString(childPrefix + node.RuleText + "\n")
	}

	// Render children
	for i, child := range node.Children {
		renderNodeASCII(sb, child, childPrefix, i == len(node.Children)-1)
	}
}

func (node *DerivationNode) factDisplay() string {
	if node.FactText != "" {
		return node.FactText
	}
	return node.Fact.String()
}

// RenderJSON renders the proof tree as JSON.
func (trace *DerivationTrace) RenderJSON() ([]byte, error) {
	type jsonNode struct {
		ID       string      `json:"id"`
		ParentID string      `json:"parent_id,omitzero"`
		Fact     string      `json:"fact"`
		Source   string      `json:"source"`
		Rule     string      `json:"rule,omitzero"`
		RuleText string      `json:"rule_text,omitzero"`
		Partial  bool        `json:"partial,omitzero"`
		Note     string      `json:"note,omitzero"`
		Depth    int         `json:"depth"`
		Children []*jsonNode `json:"children,omitzero"`
	}

	var convertNode func(*DerivationNode) *jsonNode
	convertNode = func(n *DerivationNode) *jsonNode {
		jn := &jsonNode{
			ID:       n.ID,
			ParentID: n.ParentID,
			Fact:     n.factDisplay(),
			Source:   string(n.Source),
			Rule:     n.RuleName,
			RuleText: n.RuleText,
			Partial:  n.Partial,
			Note:     n.Note,
			Depth:    n.Depth,
		}
		for _, child := range n.Children {
			jn.Children = append(jn.Children, convertNode(child))
		}
		return jn
	}

	type jsonTrace struct {
		Query    string      `json:"query"`
		Duration string      `json:"duration"`
		Roots    []*jsonNode `json:"roots"`
	}

	jt := jsonTrace{
		Query:    trace.Query,
		Duration: trace.Duration.String(),
	}
	for _, root := range trace.RootNodes {
		jt.Roots = append(jt.Roots, convertNode(root))
	}

	return json.MarshalIndent(jt, "", "  ")
}
