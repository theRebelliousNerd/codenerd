package northstar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"codenerd/internal/atomicfile"
	"codenerd/internal/logging"
)

// =============================================================================
// SINGLE VISION AUTHORITY
// =============================================================================
//
// DECISION (northstar TODO P0 "Single vision authority").
//
// There were three artifacts holding the same truth and no arrow between them:
//
//	.nerd/northstar.json  written by the chat wizard and `nerd northstar load`
//	.nerd/northstar.mg    written by the same two writers
//	.nerd/northstar_knowledge.db  written by Store.SaveVision, read by the
//	                              Guardian, /alignment and the campaign risk gate
//
// A user who ran the wizard configured the JSON. The Guardian read the SQLite
// row, which nothing wrote. /alignment therefore reported "No vision defined"
// against a project that had one, and campaigns scored risk against an empty
// vision. Reverse case: `nerd northstar load` wrote the DB, then the wizard's
// JSON reload showed stale content.
//
// The authority is now stated once, here, and enforced by SyncVisionAuthority:
//
//	The Mangle kernel is the executive: everything that DECIDES reads
//	northstar_* facts. Those facts are projected from exactly one place, the
//	SQLite Store, which is therefore the durable record. .nerd/northstar.json
//	and .nerd/northstar.mg are an IMPORT surface (a human or a wizard edits
//	them) and an EXPORT surface (so operators can read and diff the vision) --
//	never an authority anything reads to decide.
//
// Reconciliation is bidirectional because both surfaces have legitimate
// writers, and last-writer-wins on wall clock is the only ordering available
// between a file and a row. Ties and equal content resolve to "do nothing" so
// that a boot never rewrites files it did not change.
//
// Guardian.Initialize calls SyncVisionAuthority, so every boot path -- chat,
// shared chat, campaign observer, CLI -- converges on the same vision without
// each one remembering to.

// VisionSyncDirection reports which way SyncVisionAuthority moved the vision.
type VisionSyncDirection string

const (
	// SyncNoop means both surfaces already agreed (or neither exists).
	SyncNoop VisionSyncDirection = "noop"
	// SyncImported means the JSON file was newer and was written into the store.
	SyncImported VisionSyncDirection = "imported"
	// SyncExported means the store was newer and was written out to JSON + .mg.
	SyncExported VisionSyncDirection = "exported"
	// SyncRejected means the JSON surface could not be parsed or failed
	// ValidateVision. Nothing was written anywhere: the store stays the
	// authority and the operator's file is left exactly as they wrote it, so
	// they can fix it rather than find it overwritten by an export.
	SyncRejected VisionSyncDirection = "rejected"
)

// VisionSyncResult describes what SyncVisionAuthority did.
type VisionSyncResult struct {
	Direction VisionSyncDirection
	Vision    *Vision
	JSONPath  string
	ManglePat string
	// MangleRepaired is true if reconciliation replaced the generated export.
	MangleRepaired bool
	// MangleError is projection debt after a successful authority reconciliation.
	MangleError error
}

// VisionJSONFileName / VisionMangleFileName are the operator-facing surfaces.
const (
	VisionJSONFileName   = "northstar.json"
	VisionMangleFileName = "northstar.mg"
)

// WizardDocument is the on-disk shape of .nerd/northstar.json.
//
// It mirrors chat.NorthstarWizardState (capitalised keys, no capability/risk
// IDs) because that is what the wizard marshals. Keeping the decoder here --
// rather than a third private copy in cmd/nerd -- is the point: every reader of
// the JSON surface now agrees on its shape.
type WizardDocument struct {
	Mission        string              `json:"Mission"`
	Problem        string              `json:"Problem"`
	Vision         string              `json:"Vision"`
	Personas       []WizardPersona     `json:"Personas"`
	Capabilities   []WizardCapability  `json:"Capabilities"`
	Risks          []WizardRisk        `json:"Risks"`
	Requirements   []WizardRequirement `json:"Requirements"`
	Constraints    []string            `json:"Constraints"`
	ResearchDocs   []string            `json:"ResearchDocs,omitempty"`
	ExtractedFacts []string            `json:"ExtractedFacts,omitempty"`
	Meta           *WizardDocumentMeta `json:"Meta,omitempty"`
}

// WizardDocumentMeta carries the store timestamps through the JSON surface so
// an export followed by an import is a fixed point rather than a clock reset.
type WizardDocumentMeta struct {
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WizardPersona mirrors the wizard's persona shape.
type WizardPersona struct {
	Name       string   `json:"name"`
	PainPoints []string `json:"pain_points"`
	Needs      []string `json:"needs"`
}

// WizardCapability mirrors the wizard's capability shape. ID is optional: the
// wizard does not write one, so importers synthesise cap_<n>.
type WizardCapability struct {
	ID          string   `json:"id,omitempty"`
	Description string   `json:"description"`
	Timeline    string   `json:"timeline"`
	Priority    string   `json:"priority"`
	Serves      []string `json:"serves,omitempty"`
}

// WizardRisk mirrors the wizard's risk shape. The mitigation status, evidence
// and waiver fields are optional; a risk without them is a proposal.
type WizardRisk struct {
	ID                 string               `json:"id,omitempty"`
	Description        string               `json:"description"`
	Likelihood         string               `json:"likelihood"`
	Impact             string               `json:"impact"`
	Mitigation         string               `json:"mitigation"`
	MitigationStatus   MitigationStatus     `json:"mitigation_status,omitempty"`
	MitigationEvidence []MitigationEvidence `json:"mitigation_evidence,omitempty"`
	Waiver             *RiskWaiver          `json:"waiver,omitempty"`
}

// WizardRequirement mirrors the wizard's requirement shape.
type WizardRequirement struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Priority    string   `json:"priority"`
	Source      string   `json:"source,omitempty"`
	Supports    []string `json:"supports,omitempty"`
	Addresses   []string `json:"addresses,omitempty"`
}

// ToVision converts the on-disk document into the canonical domain model,
// synthesising the IDs the JSON surface does not carry.
func (d *WizardDocument) ToVision() *Vision {
	if d == nil {
		return nil
	}
	v := &Vision{
		Mission:      strings.TrimSpace(d.Mission),
		Problem:      strings.TrimSpace(d.Problem),
		VisionStmt:   strings.TrimSpace(d.Vision),
		Personas:     make([]Persona, 0, len(d.Personas)),
		Capabilities: make([]Capability, 0, len(d.Capabilities)),
		Risks:        make([]Risk, 0, len(d.Risks)),
		Requirements: make([]Requirement, 0, len(d.Requirements)),
		Constraints:  append([]string(nil), d.Constraints...),
	}
	if v.Constraints == nil {
		v.Constraints = []string{}
	}
	for _, p := range d.Personas {
		v.Personas = append(v.Personas, Persona{
			Name:       p.Name,
			PainPoints: append([]string(nil), p.PainPoints...),
			Needs:      append([]string(nil), p.Needs...),
		})
	}
	for i, c := range d.Capabilities {
		id := strings.TrimSpace(c.ID)
		if id == "" {
			id = fmt.Sprintf("cap_%d", i+1)
		}
		v.Capabilities = append(v.Capabilities, Capability{
			ID:          id,
			Description: c.Description,
			Timeline:    c.Timeline,
			Priority:    c.Priority,
			Serves:      append([]string(nil), c.Serves...),
		})
	}
	for i, r := range d.Risks {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			id = fmt.Sprintf("risk_%d", i+1)
		}
		risk := cloneRisk(Risk(r))
		risk.ID = id
		risk.MitigationStatus = MitigationStatus(normalizeEnumWord(string(r.MitigationStatus)))
		v.Risks = append(v.Risks, risk)
	}
	for i, r := range d.Requirements {
		id := strings.ToLower(strings.TrimSpace(r.ID))
		if id == "" {
			id = fmt.Sprintf("req_%d", i+1)
		}
		v.Requirements = append(v.Requirements, Requirement{
			ID:          id,
			Type:        r.Type,
			Description: r.Description,
			Priority:    r.Priority,
			Source:      r.Source,
			Supports:    append([]string(nil), r.Supports...),
			Addresses:   append([]string(nil), r.Addresses...),
		})
	}
	if d.Meta != nil {
		v.CreatedAt = d.Meta.CreatedAt
		v.UpdatedAt = d.Meta.UpdatedAt
	}
	return v
}

// WizardDocumentFromVision renders the canonical model back onto the JSON
// surface. IDs are preserved so an export/import round trip is stable.
func WizardDocumentFromVision(v *Vision) *WizardDocument {
	if v == nil {
		return nil
	}
	d := &WizardDocument{
		Mission:     v.Mission,
		Problem:     v.Problem,
		Vision:      v.VisionStmt,
		Constraints: append([]string(nil), v.Constraints...),
		Meta:        &WizardDocumentMeta{CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt},
	}
	if d.Constraints == nil {
		d.Constraints = []string{}
	}
	for _, p := range v.Personas {
		d.Personas = append(d.Personas, WizardPersona{
			Name:       p.Name,
			PainPoints: append([]string(nil), p.PainPoints...),
			Needs:      append([]string(nil), p.Needs...),
		})
	}
	for _, c := range v.Capabilities {
		d.Capabilities = append(d.Capabilities, WizardCapability{
			ID:          c.ID,
			Description: c.Description,
			Timeline:    c.Timeline,
			Priority:    c.Priority,
			Serves:      append([]string(nil), c.Serves...),
		})
	}
	for _, r := range v.Risks {
		d.Risks = append(d.Risks, WizardRisk(cloneRisk(r)))
	}
	for _, r := range v.Requirements {
		d.Requirements = append(d.Requirements, WizardRequirement{
			ID:          r.ID,
			Type:        r.Type,
			Description: r.Description,
			Priority:    r.Priority,
			Source:      r.Source,
			Supports:    append([]string(nil), r.Supports...),
			Addresses:   append([]string(nil), r.Addresses...),
		})
	}
	if d.Personas == nil {
		d.Personas = []WizardPersona{}
	}
	if d.Capabilities == nil {
		d.Capabilities = []WizardCapability{}
	}
	if d.Risks == nil {
		d.Risks = []WizardRisk{}
	}
	if d.Requirements == nil {
		d.Requirements = []WizardRequirement{}
	}
	return d
}

// LoadVisionJSON reads .nerd/northstar.json and returns the vision it holds.
// Returns (nil, nil) when the file does not exist -- an absent import surface is
// not an error, it just means the store is the only writer.
func LoadVisionJSON(nerdDir string) (*Vision, error) {
	v, _, err := readVisionJSON(nerdDir)
	return v, err
}

func readVisionJSON(nerdDir string) (*Vision, bool, error) {
	path := filepath.Join(nerdDir, VisionJSONFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	var doc WizardDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, true, fmt.Errorf("%w: parse %s: %w", ErrVisionImportRejected, path, err)
	}
	v := doc.ToVision()
	if v == nil || v.Mission == "" {
		// A JSON file with no mission is a half-finished wizard run, not a
		// vision. Importing it would flip northstar_defined() on and start
		// gating campaigns against nothing.
		return nil, true, nil
	}
	if err := ValidateVision(v); err != nil {
		return nil, true, fmt.Errorf("%s: %w", path, err)
	}
	return v, true, nil
}

// WriteVisionJSON writes the export surface. It is a no-op when the file
// already holds an equivalent vision, so a boot does not churn the mtime and
// re-trigger an import on the next boot.
func WriteVisionJSON(nerdDir string, v *Vision) (bool, error) {
	if v == nil {
		return false, fmt.Errorf("vision is nil")
	}
	if err := os.MkdirAll(nerdDir, 0755); err != nil {
		return false, fmt.Errorf("create %s: %w", nerdDir, err)
	}
	path := filepath.Join(nerdDir, VisionJSONFileName)
	if existing, err := LoadVisionJSON(nerdDir); err == nil && existing != nil && VisionsEquivalent(existing, v) {
		return false, nil
	}
	data, err := json.MarshalIndent(WizardDocumentFromVision(v), "", "  ")
	if err != nil {
		return false, fmt.Errorf("marshal vision: %w", err)
	}
	// Atomic, because LoadVisionJSON returns a hard error on a parse failure
	// rather than falling back. A torn write here does not lose one boot's
	// export -- it makes every later load fail, which is fail-closed becoming
	// fail-forever, the exact case internal/atomicfile's doc describes for
	// `nerd init`.
	if err := atomicfile.WriteFile(path, append(data, '\n'), 0644); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

// WriteVisionMangle writes .nerd/northstar.mg from the vision's own ToFacts.
//
// Rendering the file from ToFacts rather than a hand-written generator is what
// keeps the file and the kernel in agreement: previously three independent
// generators (chat wizard, cmd_northstar, ToFacts) each decided how to encode a
// capability, and they had already drifted on persona IDs.
func WriteVisionMangle(nerdDir string, v *Vision) error {
	_, err := repairVisionMangleFile(nerdDir, v)
	return err
}

func repairVisionMangleFile(nerdDir string, v *Vision) (bool, error) {
	if v == nil {
		return false, fmt.Errorf("vision is nil")
	}
	path := filepath.Join(nerdDir, VisionMangleFileName)
	want := []byte(RenderVisionMangle(v))
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("generated export %s is not a regular file", path)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			return false, fmt.Errorf("read %s: %w", path, err)
		}
		if bytes.Equal(got, want) {
			return false, nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	if err := os.MkdirAll(nerdDir, 0755); err != nil {
		return false, fmt.Errorf("create %s: %w", nerdDir, err)
	}
	// Atomic for the same reason as the JSON surface: this file is loaded into
	// the kernel, and a half-written fact file is a parse error at boot.
	if err := atomicfile.WriteFile(path, want, 0644); err != nil {
		return false, err
	}
	return true, nil
}

// RenderVisionMangle renders a vision as a loadable .mg fact file.
func RenderVisionMangle(v *Vision) string {
	var sb strings.Builder
	sb.WriteString("# Northstar Vision Facts\n")
	sb.WriteString("# GENERATED from the northstar knowledge store - do not hand-edit.\n")
	sb.WriteString("# Edit .nerd/northstar.json (or run the /northstar wizard) and reboot;\n")
	sb.WriteString("# northstar.SyncVisionAuthority reconciles the two on every boot.\n")
	sb.WriteString("# Schema declarations live in internal/core/defaults/schemas_misc.mg\n\n")
	for _, fact := range v.ToFacts() {
		sb.WriteString(fact.String())
		sb.WriteString("\n")
	}
	return sb.String()
}

// VisionsEquivalent compares two visions ignoring timestamps.
//
// Timestamps are excluded deliberately: they are bookkeeping, and including
// them would make every comparison unequal and every boot rewrite both files.
func VisionsEquivalent(a, b *Vision) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.DeepEqual(normalizeVision(a), normalizeVision(b))
}

func normalizeVision(v *Vision) Vision {
	c := *cloneVision(v)
	c.CreatedAt = time.Time{}
	c.UpdatedAt = time.Time{}
	if c.Personas == nil {
		c.Personas = []Persona{}
	}
	if c.Capabilities == nil {
		c.Capabilities = []Capability{}
	}
	if c.Risks == nil {
		c.Risks = []Risk{}
	}
	if c.Requirements == nil {
		c.Requirements = []Requirement{}
	}
	if c.Constraints == nil {
		c.Constraints = []string{}
	}
	for i := range c.Personas {
		if c.Personas[i].PainPoints == nil {
			c.Personas[i].PainPoints = []string{}
		}
		if c.Personas[i].Needs == nil {
			c.Personas[i].Needs = []string{}
		}
	}
	for i := range c.Capabilities {
		if c.Capabilities[i].Serves == nil {
			c.Capabilities[i].Serves = []string{}
		}
	}
	for i := range c.Risks {
		if len(c.Risks[i].MitigationEvidence) == 0 {
			c.Risks[i].MitigationEvidence = nil
		}
		if w := c.Risks[i].Waiver; w != nil {
			// A JSON round trip drops the monotonic reading and may change the
			// zone representation; compare the instant, not the encoding.
			w.Expires = w.Expires.UTC().Round(0)
		}
	}
	for i := range c.Requirements {
		if c.Requirements[i].Supports == nil {
			c.Requirements[i].Supports = []string{}
		}
		if c.Requirements[i].Addresses == nil {
			c.Requirements[i].Addresses = []string{}
		}
	}
	return c
}

// SyncVisionAuthority reconciles .nerd/northstar.json with the store and
// returns the vision that won.
//
// Ordering rules, in the order they are applied:
//
//  1. Neither surface has a vision -> noop.
//  2. Only the JSON has one -> import it (this is the wizard-then-/alignment
//     path that used to silently report "no vision defined").
//  3. Only the store has one -> export JSON and .mg (this is the
//     `nerd northstar load`-then-wizard-reload path).
//  4. Both, semantically equal -> no authority changes, but repair a stale or
//     missing generated export.
//  5. Both, different -> the JSON file's mtime versus the store's updated_at
//     decides. Wall clock is the only ordering that exists between a file and a
//     row; ties go to the store because the store is what the kernel projects.
func SyncVisionAuthority(store *Store, nerdDir string) (VisionSyncResult, error) {
	return syncVisionAuthority(store, nerdDir, nil)
}

func syncVisionAuthority(store *Store, nerdDir string, expected *Vision) (VisionSyncResult, error) {
	res := VisionSyncResult{
		Direction: SyncNoop,
		JSONPath:  filepath.Join(nerdDir, VisionJSONFileName),
		ManglePat: filepath.Join(nerdDir, VisionMangleFileName),
	}
	if store == nil {
		return res, fmt.Errorf("store is nil")
	}

	stored, err := store.LoadVision()
	if err != nil {
		return res, fmt.Errorf("load stored vision: %w", err)
	}
	if expected != nil && VisionDigest(stored) != VisionDigest(expected) {
		return res, &BaseStaleError{Expected: VisionDigest(expected), Actual: VisionDigest(stored)}
	}
	fileVision, jsonExists, err := readVisionJSON(nerdDir)
	if err == nil && jsonExists && stored != nil && fileVision == nil {
		err = fmt.Errorf("%w: %s does not define a mission", ErrVisionImportRejected, res.JSONPath)
	}
	if err != nil {
		// A corrupt or invalid import surface must not take the guardian down,
		// and must not be "repaired" by exporting the store over it: that used
		// to silently discard the operator's edit. Nothing is written; the
		// store stays authoritative and the caller gets the diagnostics.
		logging.Get(logging.CategoryNorthstar).Warn(
			"northstar.json rejected (%v); the store remains the sole authority and the file was left untouched", err)
		res.Direction = SyncRejected
		res.Vision = stored
		return res, err
	}
	repair := func() (VisionSyncResult, error) {
		var err error
		res.MangleRepaired, err = store.RepairVisionMangle(nerdDir, res.Vision)
		if errors.Is(err, ErrVisionBaseStale) {
			return res, err
		}
		if err != nil {
			res.MangleError = fmt.Errorf("refresh %s: %w", res.ManglePat, err)
			logging.Get(logging.CategoryNorthstar).Warn("%v", res.MangleError)
		}
		return res, nil
	}

	switch {
	case stored == nil && fileVision == nil:
		return res, nil

	case stored == nil && fileVision != nil:
		if err := store.SaveVisionIfBase(fileVision, NoVisionDigest); err != nil {
			return res, fmt.Errorf("import vision from %s: %w", res.JSONPath, err)
		}
		res.Direction = SyncImported
		res.Vision = fileVision
		logging.Get(logging.CategoryNorthstar).Info(
			"Imported vision from %s into %s (store had none)", res.JSONPath, store.Path())
		return repair()

	case stored != nil && fileVision == nil:
		if err := store.ExportVisionJSON(nerdDir, stored); err != nil {
			return res, fmt.Errorf("export vision to %s: %w", res.JSONPath, err)
		}
		res.Direction = SyncExported
		res.Vision = stored
		logging.Get(logging.CategoryNorthstar).Info(
			"Exported vision from %s to %s (no JSON surface existed)", store.Path(), res.JSONPath)
		return repair()
	}

	if VisionsEquivalent(stored, fileVision) {
		res.Vision = stored
		return repair()
	}

	jsonModTime := time.Time{}
	if info, statErr := os.Stat(res.JSONPath); statErr == nil {
		jsonModTime = info.ModTime()
	}
	if jsonModTime.After(stored.UpdatedAt) {
		imported := cloneVision(fileVision)
		imported.CreatedAt = stored.CreatedAt
		imported.UpdatedAt = time.Time{}
		if err := store.SaveVisionIfBase(imported, VisionDigest(stored)); err != nil {
			return res, fmt.Errorf("import newer vision from %s: %w", res.JSONPath, err)
		}
		res.Direction = SyncImported
		res.Vision = imported
		logging.Get(logging.CategoryNorthstar).Info(
			"Imported newer vision from %s (file %s > store %s)",
			res.JSONPath, jsonModTime.Format(time.RFC3339), stored.UpdatedAt.Format(time.RFC3339))
		return repair()
	}

	if err := store.ExportVisionJSON(nerdDir, stored); err != nil {
		return res, fmt.Errorf("export newer vision to %s: %w", res.JSONPath, err)
	}
	res.Direction = SyncExported
	res.Vision = stored
	logging.Get(logging.CategoryNorthstar).Info(
		"Exported newer vision to %s (store %s >= file %s)",
		res.JSONPath, stored.UpdatedAt.Format(time.RFC3339), jsonModTime.Format(time.RFC3339))
	return repair()
}

// FactStrings renders a vision's facts as sorted Datalog lines. Used by the CLI
// so `nerd northstar facts` reports what the kernel will actually hold rather
// than whatever a stale .mg file says.
func FactStrings(v *Vision) []string {
	if v == nil {
		return nil
	}
	facts := v.ToFacts()
	out := make([]string, 0, len(facts))
	for _, f := range facts {
		out = append(out, f.String())
	}
	sort.Strings(out)
	return out
}
