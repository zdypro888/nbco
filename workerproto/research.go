package workerproto

import "encoding/json"

// ResearchTool is a hub-provided, read-only schema, never an executable
// endpoint, command or set of credentials.
type ResearchTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ResearchRequest struct {
	RunID   int64           `json:"run_id"`
	ClaimID string          `json:"claim_id"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
}

func IsResearchTool(name string) bool {
	switch name {
	case "search_web", "fetch_url", "browse_web":
		return true
	}
	return false
}
