package system

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"
	"codenerd/internal/types"
)

// AgentOnDisk represents a user-defined agent discovered under .nerd/agents/.
// The canonical storage key is the directory name; its knowledge DB is stored
// under .nerd/shards/{lower(name)}_knowledge.db.
type AgentOnDisk struct {
	ID     string
	DBPath string
}

// DiscoverAgentsOnDisk scans .nerd/agents/* for prompts.yaml and returns discovered agents.
func DiscoverAgentsOnDisk(workspace string) ([]AgentOnDisk, error) {
	if strings.TrimSpace(workspace) == "" {
		return nil, fmt.Errorf("workspace is empty")
	}

	agentsDir := filepath.Join(workspace, ".nerd", "agents")
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read agents dir: %w", err)
	}

	discovered := make([]AgentOnDisk, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		agentID := entry.Name()
		if strings.TrimSpace(agentID) == "" {
			continue
		}

		promptsPath := filepath.Join(agentsDir, agentID, "prompts.yaml")
		if _, err := os.Stat(promptsPath); err != nil {
			continue
		}

		dbPath := types.AgentKnowledgeDBPath(filepath.Join(workspace, ".nerd"), agentID)
		discovered = append(discovered, AgentOnDisk{ID: agentID, DBPath: dbPath})
	}

	sort.Slice(discovered, func(i, j int) bool {
		return strings.ToLower(discovered[i].ID) < strings.ToLower(discovered[j].ID)
	})
	return discovered, nil
}

type agentRegistryFile struct {
	Version   string               `json:"version"`
	CreatedAt string               `json:"created_at"`
	Agents    []agentRegistryAgent `json:"agents"`
}

type agentRegistryAgent struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	KnowledgePath string   `json:"knowledge_path"`
	KBSize        int      `json:"kb_size"`
	CreatedAt     string   `json:"created_at,omitempty"`
	Status        string   `json:"status"`
	Tools         []string `json:"tools,omitempty"`
	// Domains are the technology keys the agent is expert in ("go",
	// "bubbletea"): init writes the catalog key that created the agent.
	// Boot asserts them as shard_agent_domain (shard_expert_facts.go).
	// Absent (nil) means never decided: boot derives them once and records
	// them, an empty list included ("decided: none"), through
	// recordAgentDomains.
	Domains []string `json:"domains,omitzero"`
	// Topics are the agent's research topics (init writes them): the
	// subjects the background knowledge refresh keeps current, beside its
	// domains' pinned packages (knowledge_refresh.go).
	Topics []string `json:"topics,omitzero"`
	// Authority is what the user grants the agent beyond advice. "mandate":
	// a requirement its consultation names (REQUIRE <TestName>) binds the
	// turn, which is not verified until that test passes in the turn's own
	// run (turn_mandate_unmet, policy/shard_experts.mg). Absent: its
	// requirements are advice.
	Authority []string `json:"authority,omitzero"`
}

// SyncAgentRegistryFromDisk ensures .nerd/agents.json is present and up-to-date with
// the current set of .nerd/agents/*/prompts.yaml directories. It is intentionally
// best-effort: failures should not block boot.
func SyncAgentRegistryFromDisk(workspace string) error {
	discovered, err := DiscoverAgentsOnDisk(workspace)
	if err != nil {
		return err
	}
	_, err = SyncAgentRegistryFromDiscovered(workspace, discovered)
	return err
}

// SyncAgentRegistryFromDiscovered upserts discovered agents into .nerd/agents.json.
// Returns true when the registry file was modified.
func SyncAgentRegistryFromDiscovered(workspace string, discovered []AgentOnDisk) (bool, error) {
	if strings.TrimSpace(workspace) == "" {
		return false, fmt.Errorf("workspace is empty")
	}

	nerdDir := filepath.Join(workspace, ".nerd")
	if err := os.MkdirAll(nerdDir, 0755); err != nil {
		return false, fmt.Errorf("create .nerd dir: %w", err)
	}

	registryPath := filepath.Join(nerdDir, "agents.json")
	reg, existingBytes, err := loadAgentRegistry(registryPath)
	if err != nil {
		return false, fmt.Errorf("load agents registry: %w", err)
	}

	index := buildAgentIndex(reg.Agents)
	changed := mergeDiscoveredAgents(&reg, discovered, index)

	return writeAgentRegistry(registryPath, reg, existingBytes, changed)
}

func loadAgentRegistry(registryPath string) (agentRegistryFile, []byte, error) {
	var existingBytes []byte
	if data, err := os.ReadFile(registryPath); err == nil {
		existingBytes = data
	}

	reg := agentRegistryFile{
		Version:   "1.5.0",
		CreatedAt: time.Now().Format(time.RFC3339),
		Agents:    []agentRegistryAgent{},
	}

	if len(existingBytes) > 0 {
		if err := json.Unmarshal(existingBytes, &reg); err != nil {
			return reg, existingBytes, err
		}
		if strings.TrimSpace(reg.Version) == "" {
			reg.Version = "1.5.0"
		}
		if strings.TrimSpace(reg.CreatedAt) == "" {
			reg.CreatedAt = time.Now().Format(time.RFC3339)
		}
	}

	return reg, existingBytes, nil
}

func buildAgentIndex(agents []agentRegistryAgent) map[string]int {
	index := make(map[string]int, len(agents))
	for i, a := range agents {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		index[strings.ToLower(name)] = i
	}
	return index
}

func getAgentStatusAndSize(dbPath string) (string, int) {
	status := "ready"
	kbSize := 0
	if _, err := os.Stat(dbPath); err != nil {
		status = "missing_db"
	} else {
		if count, err := countAgentAtoms(dbPath); err == nil {
			kbSize = count
		}
	}
	return status, kbSize
}

func updateExistingAgent(existing *agentRegistryAgent, dbPath, status string, kbSize int, now string) bool {
	changed := false

	// Preserve user-edited fields when present.
	if strings.TrimSpace(existing.Type) == "" {
		existing.Type = "user"
	}
	if strings.TrimSpace(existing.Status) == "" {
		existing.Status = status
	}
	if strings.TrimSpace(existing.CreatedAt) == "" {
		existing.CreatedAt = now
	}

	// Always refresh knowledge path (it is derivable from disk).
	if existing.KnowledgePath != dbPath {
		existing.KnowledgePath = dbPath
		changed = true
	}
	// Refresh status/size when we can compute it.
	if existing.Status != status {
		existing.Status = status
		changed = true
	}
	if existing.KBSize != kbSize && kbSize > 0 {
		existing.KBSize = kbSize
		changed = true
	}

	return changed
}

func mergeDiscoveredAgents(reg *agentRegistryFile, discovered []AgentOnDisk, index map[string]int) bool {
	now := time.Now().Format(time.RFC3339)
	changed := false

	for _, agent := range discovered {
		id := strings.TrimSpace(agent.ID)
		if id == "" {
			continue
		}

		dbPath := strings.TrimSpace(agent.DBPath)
		status, kbSize := getAgentStatusAndSize(dbPath)

		key := strings.ToLower(id)
		if idx, ok := index[key]; ok {
			existing := reg.Agents[idx]
			if updateExistingAgent(&existing, dbPath, status, kbSize, now) {
				changed = true
			}
			reg.Agents[idx] = existing
			continue
		}

		reg.Agents = append(reg.Agents, agentRegistryAgent{
			Name:          id,
			Type:          "user",
			KnowledgePath: dbPath,
			KBSize:        kbSize,
			CreatedAt:     now,
			Status:        status,
		})
		index[key] = len(reg.Agents) - 1
		changed = true
	}

	return changed
}

func writeAgentRegistry(registryPath string, reg agentRegistryFile, existingBytes []byte, changed bool) (bool, error) {
	// Stable ordering by name.
	sort.Slice(reg.Agents, func(i, j int) bool {
		return strings.ToLower(reg.Agents[i].Name) < strings.ToLower(reg.Agents[j].Name)
	})

	newBytes, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return false, fmt.Errorf("marshal agents registry: %w", err)
	}
	newBytes = append(newBytes, '\n')

	// Avoid touching the file if nothing changed.
	if !changed && len(existingBytes) > 0 && string(existingBytes) == string(newBytes) {
		return false, nil
	}
	if len(existingBytes) > 0 && string(existingBytes) == string(newBytes) {
		return false, nil
	}

	if err := os.WriteFile(registryPath, newBytes, 0644); err != nil {
		return false, fmt.Errorf("write agents registry: %w", err)
	}
	return true, nil
}

// recordAgentDomains writes boot-derived domains into .nerd/agents.json for
// the agents (by lower-cased name) whose entry has none yet, through the
// registry's own reader and writer. An entry that already has domains, even
// an empty list, is never touched: init, the user or an earlier boot decided
// it. Each recorded list is non-nil, so "derived, none found" is written as
// an empty list and not derived again.
func recordAgentDomains(workspace string, domains map[string][]string) (bool, error) {
	if strings.TrimSpace(workspace) == "" || len(domains) == 0 {
		return false, nil
	}
	registryPath := filepath.Join(workspace, ".nerd", "agents.json")
	reg, existingBytes, err := loadAgentRegistry(registryPath)
	if err != nil {
		return false, fmt.Errorf("load agents registry: %w", err)
	}
	changed := false
	for i := range reg.Agents {
		agent := &reg.Agents[i]
		if agent.Domains != nil {
			continue
		}
		derived, ok := domains[strings.ToLower(strings.TrimSpace(agent.Name))]
		if !ok {
			continue
		}
		agent.Domains = append([]string{}, derived...)
		sort.Strings(agent.Domains)
		changed = true
	}
	if !changed {
		return false, nil
	}
	return writeAgentRegistry(registryPath, reg, existingBytes, true)
}

// UserAgentDefinition is the runtime-relevant slice of a .nerd/agents.json
// entry: the agent's name and the tool names it is allowed to call.
type UserAgentDefinition struct {
	Name  string
	Tools []string
}

// LoadUserAgentDefinitions reads .nerd/agents.json and returns the declared
// user agents.
//
// The `tools` array in that file has been written since agent creation
// (internal/init/agents.go:472-473 via GetToolsForAgentType, persisted at :616
// and :710) and read by nothing. An agent therefore declared a toolchain and
// then executed with whatever the /general fallback happened to grant, which is
// read-only — so a specialist asked to change code could only produce prose.
// registerUserAgentConfigAtoms in factory.go is the consumer that closes the loop.
//
// Best-effort: a missing or malformed registry yields no definitions rather
// than an error, because boot must not fail on a user-editable cache file.
func LoadUserAgentDefinitions(workspace string) []UserAgentDefinition {
	if strings.TrimSpace(workspace) == "" {
		return nil
	}
	registryPath := filepath.Join(workspace, ".nerd", "agents.json")
	reg, _, err := loadAgentRegistry(registryPath)
	if err != nil {
		return nil
	}

	defs := make([]UserAgentDefinition, 0, len(reg.Agents))
	for _, agent := range reg.Agents {
		name := strings.TrimSpace(agent.Name)
		if name == "" {
			continue
		}
		defs = append(defs, UserAgentDefinition{
			Name:  name,
			Tools: append([]string(nil), agent.Tools...),
		})
	}
	return defs
}

func countAgentAtoms(dbPath string) (int, error) {
	dsn, err := sqlitepath.LiveURI(dbPath, "mode=ro", false)
	if err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	sqlpragmas.ApplyDefaultPragmas(db, sqlpragmas.ProfileReadOnly)

	for _, query := range []string{"SELECT COUNT(*) FROM knowledge_atoms", "SELECT COUNT(*) FROM prompt_atoms"} {
		var count int
		err := db.QueryRow(query).Scan(&count)
		if err == nil {
			return count, nil
		}
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			continue
		}
	}
	return 0, nil
}
