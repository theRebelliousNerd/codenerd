package shards

import (
	"sort"
	"strings"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/types"
)

// queryToolsFromKernel queries the Mangle kernel for registered tools.
func (sm *ShardManager) queryToolsFromKernel() []types.ToolInfo {
	if sm.kernel == nil {
		logging.ShardsDebug("queryToolsFromKernel: no kernel available")
		return nil
	}

	logging.ShardsDebug("queryToolsFromKernel: querying tool_registered predicate")

	// Query all registered tools
	registeredFacts, err := sm.kernel.Query("tool_registered")
	if err != nil || len(registeredFacts) == 0 {
		logging.ShardsDebug("queryToolsFromKernel: no registered tools found")
		return nil
	}
	logging.ShardsDebug("queryToolsFromKernel: found %d registered tools", len(registeredFacts))

	// Build a map of tool names for lookup
	toolNames := make([]string, 0, len(registeredFacts))
	for _, fact := range registeredFacts {
		if len(fact.Args) >= 1 {
			if name, ok := fact.Args[0].(string); ok {
				toolNames = append(toolNames, name)
			}
		}
	}

	if len(toolNames) == 0 {
		return nil
	}

	// Query descriptions and binary paths
	descFacts, _ := sm.kernel.Query("tool_description")
	pathFacts, _ := sm.kernel.Query("tool_binary_path")

	// Build lookup maps
	descriptions := make(map[string]string)
	for _, fact := range descFacts {
		if len(fact.Args) >= 2 {
			if name, ok := fact.Args[0].(string); ok {
				if desc, ok := fact.Args[1].(string); ok {
					descriptions[name] = desc
				}
			}
		}
	}

	binaryPaths := make(map[string]string)
	for _, fact := range pathFacts {
		if len(fact.Args) >= 2 {
			if name, ok := fact.Args[0].(string); ok {
				if path, ok := fact.Args[1].(string); ok {
					binaryPaths[name] = path
				}
			}
		}
	}

	// Build ToolInfo slice
	tools := make([]types.ToolInfo, 0, len(toolNames))
	for _, name := range toolNames {
		tools = append(tools, types.ToolInfo{
			Name:        name,
			Description: descriptions[name],
			BinaryPath:  binaryPaths[name],
		})
	}

	return tools
}

// ToolRelevanceQuery holds parameters for intelligent tool discovery.
type ToolRelevanceQuery struct {
	ShardType   string
	IntentVerb  string
	TargetFile  string
	TokenBudget int
}

func (sm *ShardManager) queryRelevantTools(query ToolRelevanceQuery) []types.ToolInfo {
	if sm.kernel == nil {
		return nil
	}

	relevant := make(map[string]bool)
	collect := func(predicate, selector string) {
		rows, err := routeToolRows(sm.kernel, predicate, 2, selector)
		if err != nil {
			logging.Get(logging.CategoryKernel).Warn("Tool discovery query %s failed: %v", predicate, err)
			return
		}
		for _, row := range rows {
			relevant[types.ExtractString(row.Args[1])] = true
		}
	}
	collect("shard_route_base_tool", query.ShardType)
	if query.IntentVerb != "" {
		collect("shard_route_intent_tool", query.IntentVerb)
	}

	tools := sm.queryToolsFromKernel()
	if len(relevant) != 0 {
		selected := tools[:0]
		for _, tool := range tools {
			if relevant[tool.Name] {
				selected = append(selected, tool)
			}
		}
		tools = selected
	}
	sm.sortToolsByPriority(tools, query.ShardType)
	return sm.trimToTokenBudget(tools, query.TokenBudget)
}

// routeToolRows uses the Cortex argument index for a known selector. A small
// custom kernel may only implement bare predicates, which are filtered here.
func routeToolRows(kernel types.Kernel, predicate string, arity int, selector string) ([]types.Fact, error) {
	atom := normalizeMangleAtom(selector)
	if atom == "" {
		return nil, nil
	}
	if indexed, ok := kernel.(interface {
		QueryBound(string, int, map[int]any) ([]types.Fact, error)
	}); ok {
		return indexed.QueryBound(predicate, arity, map[int]any{0: types.MangleAtom(atom)})
	}
	rows, err := kernel.Query(predicate)
	if err != nil {
		return nil, err
	}
	matching := make([]types.Fact, 0, len(rows))
	for _, row := range rows {
		if len(row.Args) == arity && types.ExtractString(row.Args[0]) == atom {
			matching = append(matching, row)
		}
	}
	return matching, nil
}

func (sm *ShardManager) assertToolRoutingContext(query ToolRelevanceQuery) {
	if sm.kernel == nil {
		return
	}

	tx := types.NewKernelTx(sm.kernel)
	tx.Retract("current_shard_type")
	tx.Retract("current_intent")
	tx.Retract("current_time")

	shardAtom := normalizeMangleAtom(query.ShardType)
	tx.Assert(types.Fact{
		Predicate: "current_shard_type",
		Args:      []any{types.MangleAtom(shardAtom)},
	})

	if query.IntentVerb != "" {
		intentID := "/tool_routing_context"
		verbAtom := normalizeMangleAtom(query.IntentVerb)
		tx.RetractFact(types.Fact{Predicate: "user_intent", Args: []any{intentID}})
		tx.Assert(types.Fact{
			Predicate: "current_intent",
			Args:      []any{types.MangleAtom(intentID)},
		})
		tx.Assert(types.Fact{
			Predicate: "user_intent",
			Args:      []any{intentID, "/routing", types.MangleAtom(verbAtom), query.TargetFile, "_"},
		})
	}

	tx.Assert(types.Fact{
		Predicate: "current_time",
		Args:      []any{int64(time.Now().Unix())},
	})

	if err := tx.Commit(); err != nil {
		logging.Get(logging.CategoryKernel).Warn("Failed to commit tool routing context: %v", err)
	}
}

func (sm *ShardManager) sortToolsByPriority(tools []types.ToolInfo, shardType string) {
	if sm.kernel == nil || len(tools) == 0 {
		return
	}

	baseRelevanceFacts, _ := routeToolRows(sm.kernel, "tool_base_relevance", 3, shardType)
	scores := make(map[string]float64, len(baseRelevanceFacts))
	for _, fact := range baseRelevanceFacts {
		tool := types.ExtractString(fact.Args[1])
		score, _ := types.ExtractFloat64(fact.Args[2])
		scores[tool] = max(scores[tool], score)
	}
	sort.Slice(tools, func(i, j int) bool {
		scoreI, scoreJ := scores[tools[i].Name], scores[tools[j].Name]
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		return tools[i].Name < tools[j].Name
	})
}

func normalizeMangleAtom(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimLeft(value, "/")
	for strings.Contains(value, "//") {
		value = strings.ReplaceAll(value, "//", "/")
	}
	if value == "" {
		return ""
	}
	return "/" + value
}

func (sm *ShardManager) trimToTokenBudget(tools []types.ToolInfo, budget int) []types.ToolInfo {
	if budget <= 0 {
		budget = 2000
	}

	result := make([]types.ToolInfo, 0)
	tokensUsed := 0

	for _, tool := range tools {
		toolTokens := estimateTokens(tool.Name) +
			estimateTokens(tool.Description) +
			estimateTokens(tool.BinaryPath) + 20

		if tokensUsed+toolTokens <= budget {
			result = append(result, tool)
			tokensUsed += toolTokens
		} else {
			break
		}
	}

	return result
}

func estimateTokens(s string) int {
	return len(s) / 4
}

// DisableExecutiveBootGuard releases the boot guard on the running executive
// policy shard, allowing action execution. It must not disable the shard itself.
func (sm *ShardManager) DisableExecutiveBootGuard() {
	shard, ok := sm.GetRunningShardByConfigName("executive_policy")
	if !ok || shard == nil {
		return
	}
	if releaser, ok := shard.(interface{ DisableBootGuard() }); ok {
		releaser.DisableBootGuard()
	}
}

// QueryRelevantTools exposes queryRelevantTools for testing and external access.
func (sm *ShardManager) QueryRelevantTools(query ToolRelevanceQuery) []types.ToolInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.queryRelevantTools(query)
}

// AssertToolRoutingContext exposes assertToolRoutingContext for testing and external access.
func (sm *ShardManager) AssertToolRoutingContext(query ToolRelevanceQuery) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	sm.assertToolRoutingContext(query)
}
