package world

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"codenerd/internal/specs"
	"codenerd/internal/tools"
	"codenerd/internal/types"
)

// SpecLinkConfirmer confirms spec links for one workspace: the reviewer's way
// of saying "I read this section and this element together, and they agree",
// which is what clears spec_drift and spec_stale_code for the link. It is the
// implementation behind the confirm_spec_link tool (internal/tools/codedom).
//
// It records the measured fingerprints only when current source observations
// still support them. A confirmation changes the store and its kernel rows,
// leaving the source and published measurement untouched.
type SpecLinkConfirmer struct {
	kernel    types.Kernel
	workspace string
	now       func() int64
	mu        sync.Mutex
}

// NewSpecLinkConfirmer returns the confirmer of workspace's measured links.
func NewSpecLinkConfirmer(kernel types.Kernel, workspace string) *SpecLinkConfirmer {
	return &SpecLinkConfirmer{kernel: kernel, workspace: workspace, now: func() int64 { return time.Now().Unix() }}
}

// ConfirmSpecLink confirms a reviewed pair for callers without a tool context.
func (c *SpecLinkConfirmer) ConfirmSpecLink(specRef, codeRef string) (string, error) {
	return c.ConfirmSpecLinkContext(context.Background(), specRef, codeRef)
}

// ConfirmSpecLinkContext verifies that the measured pair still describes the
// reviewed source, then persists that pair without adopting new fingerprints.
func (c *SpecLinkConfirmer) ConfirmSpecLinkContext(ctx context.Context, specRef, codeRef string) (string, error) {
	specRef, codeRef = strings.TrimSpace(specRef), strings.TrimSpace(codeRef)
	if specRef == "" || codeRef == "" {
		return "", fmt.Errorf("confirm_spec_link: spec_ref and code_ref are required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := tools.CanonicalWorkspaceRoot(c.workspace)
	if err != nil {
		return "", fmt.Errorf("confirm_spec_link: %w", err)
	}
	if requestedRoot, ok := ctx.Value(tools.CtxKeyWorkspaceRoot).(string); ok && requestedRoot != "" {
		physical, err := tools.CanonicalWorkspaceRoot(requestedRoot)
		if err != nil || !sameConfirmationPath(root, physical) {
			return "", fmt.Errorf("confirm_spec_link: the confirmer belongs to another workspace")
		}
	}

	key := specs.LinkKey{Spec: specRef, Code: codeRef}
	pair, err := c.measuredPair(key)
	if err != nil {
		return "", fmt.Errorf("confirm_spec_link: %w", err)
	}
	index := scopedSpecConfirmationIndex(ctx, root, pair.code)
	first, err := pair.observe(ctx, root, index)
	if err != nil {
		return "", staleSpecConfirmation(err)
	}
	was := c.verdict(specRef, codeRef)
	confirmed := specs.Confirmation{SpecFingerprint: pair.section.fingerprint, CodeFingerprint: pair.code.fingerprint, ConfirmedAt: c.now()}
	if _, err := specs.OpenStore(root).Update(func(prev specs.Confirmations) (specs.Confirmations, error) {
		current, err := pair.observe(ctx, root, index)
		if err != nil {
			return nil, staleSpecConfirmation(err)
		}
		if current.section != first.section || !maps.Equal(current.code, first.code) {
			return nil, staleSpecConfirmation(fmt.Errorf("source bytes or addresses changed during confirmation"))
		}
		measured, err := c.measuredPair(key)
		if err != nil {
			return nil, staleSpecConfirmation(err)
		}
		if measured != pair {
			return nil, staleSpecConfirmation(fmt.Errorf("the measured pair changed during confirmation"))
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return specs.Confirm(prev, specRef, codeRef, confirmed.SpecFingerprint, confirmed.CodeFingerprint, confirmed.ConfirmedAt), nil
	}); err != nil {
		return "", fmt.Errorf("confirm_spec_link: %w", err)
	}
	if err := c.replaceRows(key, confirmed); err != nil {
		return "", fmt.Errorf("confirm_spec_link: the confirmation is saved but the kernel rows were not updated (a scan will reload them): %w", err)
	}
	return fmt.Sprintf("Confirmed the observed pair: `%s` and `%s` (section %s, element %s). It was %s.",
		specRef, codeRef, confirmed.SpecFingerprint, confirmed.CodeFingerprint, was), nil
}

func staleSpecConfirmation(err error) error {
	return fmt.Errorf("the measured spec link could not be verified; refresh the workspace and review both sources before confirming: %w", err)
}

func (c *SpecLinkConfirmer) measuredPair(key specs.LinkKey) (specConfirmationPair, error) {
	links, err := c.kernel.Query("spec_link")
	if err != nil {
		return specConfirmationPair{}, fmt.Errorf("read spec_link: %w", err)
	}
	var near []string
	linked := false
	for _, l := range links {
		if len(l.Args) < 2 {
			continue
		}
		s, e := specStr(l.Args[0]), specStr(l.Args[1])
		if s == key.Spec && e == key.Code {
			linked = true
		} else if s == key.Spec || e == key.Code {
			near = append(near, s+" <-> "+e)
		}
	}
	if !linked {
		msg := fmt.Sprintf("no link between section %q and element %q", key.Spec, key.Code)
		if len(near) > 0 {
			sort.Strings(near)
			msg += "; links that share an end: " + strings.Join(near, "; ")
		}
		return specConfirmationPair{}, fmt.Errorf("%s", msg)
	}
	section, err := c.measuredSource("spec_section", key.Spec, 1, 3)
	if err != nil {
		return specConfirmationPair{}, staleSpecConfirmation(err)
	}
	code, err := c.measuredSource("spec_element", key.Code, 2, 5)
	if err != nil {
		return specConfirmationPair{}, staleSpecConfirmation(err)
	}
	return specConfirmationPair{section: section, code: code}, nil
}

func (c *SpecLinkConfirmer) measuredSource(pred, ref string, fileAt, digestAt int) (specConfirmationSource, error) {
	rows, err := c.kernel.Query(pred)
	if err != nil {
		return specConfirmationSource{}, err
	}
	var source specConfirmationSource
	for _, r := range rows {
		if len(r.Args) <= digestAt || specStr(r.Args[0]) != ref {
			continue
		}
		if source.ref != "" {
			return specConfirmationSource{}, fmt.Errorf("ambiguous measured %s row for %q", pred, ref)
		}
		source = specConfirmationSource{ref: ref, file: specStr(r.Args[fileAt]), fingerprint: specStr(r.Args[digestAt])}
	}
	if source.file == "" || source.fingerprint == "" {
		return specConfirmationSource{}, fmt.Errorf("no complete measured %s row for %q", pred, ref)
	}
	return source, nil
}

// verdict says what the kernel judged about the link before the confirmation.
func (c *SpecLinkConfirmer) verdict(specRef, codeRef string) string {
	holds := func(pred string) bool {
		rows, err := c.kernel.Query(pred)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if len(r.Args) >= 2 && specStr(r.Args[0]) == specRef && specStr(r.Args[1]) == codeRef {
				return true
			}
		}
		return false
	}
	switch {
	case holds("spec_drift"):
		return "drifted"
	case holds("spec_stale_code"):
		return "stale (the section changed, the code did not)"
	}
	return "not drifting"
}

// replaceRows swaps the kernel's confirmation of one link for the new one and
// drops the link's changed-since rows: the sides now match what is confirmed.
func (c *SpecLinkConfirmer) replaceRows(key specs.LinkKey, now specs.Confirmation) error {
	for _, pred := range []string{"spec_confirmed", "spec_changed_since"} {
		rows, err := c.kernel.Query(pred)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if len(r.Args) >= 2 && specStr(r.Args[0]) == key.Spec && specStr(r.Args[1]) == key.Code {
				if err := c.kernel.RetractFact(r); err != nil {
					return err
				}
			}
		}
	}
	return c.kernel.Assert(types.Fact{Predicate: "spec_confirmed",
		Args: []any{key.Spec, key.Code, now.SpecFingerprint, now.CodeFingerprint, now.ConfirmedAt}})
}
