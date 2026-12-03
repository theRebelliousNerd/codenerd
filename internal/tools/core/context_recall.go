package core

import (
	"context"
	"fmt"
	"strings"

	"codenerd/internal/observation"
	"codenerd/internal/tools"
)

// maxContextSearchRecords is the working store's ceiling on records per
// search (WorkingStore.Search).
const maxContextSearchRecords = 50

// retainedHandleRedeemers are the other handle kinds the harness hands the
// model, each with the read-only verb that redeems it. recall_context accepts
// them too: a model holding an id reaches for the one recall verb, and it used
// to be told "no archived observation has id obs:sa:..." for a subagent handle
// that subagent_expand would have read (observed 2026-09-22, campaign
// 7b853890). Their offset and limit count lines.
var retainedHandleRedeemers = map[string]func(context.Context, map[string]any) (string, error){
	"obs:sa:":                           executeSubagentExpand,
	"obs:cs:":                           executeSearchExpand,
	observation.KnowledgeHandlePrefix(): executeKnowledgeRead,
}

// executeKnowledgeRead returns a knowledge row a compile withheld because it
// did not fit the prompt's retrieved-knowledge share (the "[knowledge
// withheld]" pointer names its handle). offset and max_lines count lines.
func executeKnowledgeRead(_ context.Context, args map[string]any) (string, error) {
	handle, _ := args["handle"].(string)
	offset, limit, err := retainedPageBounds(args)
	if err != nil {
		return "", err
	}
	return observation.SharedKnowledge().Read(handle, offset, limit)
}

// An omitted bound selects the default; an invalid bound cannot safely
// select an earlier page of retained evidence.
func retainedPageBounds(args map[string]any) (offset, limit int, err error) {
	for _, bound := range []struct {
		key   string
		value *int
	}{{"offset", &offset}, {"max_lines", &limit}} {
		if args[bound.key] == nil {
			continue
		}
		value, ok := tools.ArgIntStrict(args, bound.key)
		if !ok {
			return 0, 0, fmt.Errorf("%s must be an integer in the supported range", bound.key)
		}
		*bound.value = value
	}
	return offset, limit, nil
}

func RecallContextTool() *tools.Tool {
	return &tools.Tool{
		Name: "recall_context", Description: "Recover a page of an archived observation by its handle (the short number shown in the working section and in \"Observation archived\" pointers), or the retained text behind any handle the harness gave you (a subagent return obs:sa:..., a code search obs:cs:..., a withheld knowledge row obs:kn:...), or the conversation turns an eviction notice says left your window (obs:hist:..., paged in characters). Returns original revision and provenance; historical observations are not current verification.", Category: tools.CategoryGeneral, Priority: 65,
		Schema: tools.ToolSchema{Properties: map[string]tools.Property{
			"id":     {Type: "string", Description: "Observation handle exactly as shown: the short number from the working context (e.g. 27, no prefix), a retained handle (obs:sa:..., obs:cs:..., obs:kn:...), or the obs:hist:... handle an eviction notice names"},
			"query":  {Type: "string", Description: "Literal archive search when the observation handle is unknown; provide query or id"},
			"offset": {Type: "integer", Description: "Character offset, default zero (lines, for a retained handle)"},
			"limit":  {Type: "integer", Description: "With id: page characters; omitted returns the rest of the body from offset. Page only when a whole body was reported as not fitting the request. With query: number of records, at most 50. Lines, for a retained handle"},
		}}, Execute: func(ctx context.Context, args map[string]any) (string, error) {
			id, _ := args["id"].(string)
			query, _ := args["query"].(string)
			if (id == "") == (query == "") {
				return "", fmt.Errorf("provide exactly one of id or query")
			}
			for prefix, redeem := range retainedHandleRedeemers {
				if strings.HasPrefix(strings.TrimSpace(id), prefix) {
					handleArgs := map[string]any{"handle": strings.TrimSpace(id)}
					if v, ok := args["offset"]; ok {
						handleArgs["offset"] = v
					}
					if v, ok := args["limit"]; ok {
						handleArgs["max_lines"] = v
					}
					return redeem(ctx, handleArgs)
				}
			}
			if strings.HasPrefix(strings.TrimSpace(id), "obs:fr:") {
				return "", fmt.Errorf("%q is a read_file precondition token (used with apply_edits/write_file), not an archived observation body; call read_file on the path if you need its contents", strings.TrimSpace(id))
			}
			recall := tools.ContextRecallFrom(ctx)
			if recall == nil {
				return "", fmt.Errorf("working context recall unavailable")
			}
			integer := func(key string, fallback int) (int, error) {
				raw, present := args[key]
				if !present || raw == nil {
					return fallback, nil
				}
				// Exact page addresses read through the canonical strict
				// helper: fractional bounds are refused, and Mangle-sourced
				// int64 values — which the old local switch rejected
				// outright — are honored like every other integral shape.
				v, ok := tools.ArgIntStrict(args, key)
				if !ok {
					return 0, fmt.Errorf("%s must be integral", key)
				}
				return v, nil
			}
			offset, err := integer("offset", 0)
			if err != nil {
				return "", err
			}
			// A body is returned whole unless the caller pages: the default
			// page used to be 2000 characters, and a model handed a 14 KB
			// observation in 2000-character pages re-read the file instead.
			defaultLimit := 0
			if query != "" {
				defaultLimit = 10
			}
			limit, err := integer("limit", defaultLimit)
			if err != nil {
				return "", err
			}
			if query != "" {
				search, ok := recall.(interface {
					Search(context.Context, string, int, int) (string, error)
				})
				if !ok {
					return "", fmt.Errorf("context search unavailable")
				}
				// A search answers records, not characters. A model that
				// pages bodies by the thousand and then searches with the
				// same number was refused ("invalid context search bounds");
				// the store's record maximum is what it meant.
				if limit > maxContextSearchRecords {
					limit = maxContextSearchRecords
				}
				return search.Search(ctx, query, offset, limit)
			}
			return recall.Recall(ctx, id, offset, limit)
		},
	}
}
