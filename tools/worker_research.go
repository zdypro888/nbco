package tools

import (
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerproto"
)

// WorkerResearchTools is only for a verified active agent claim. Do not
// extend the worker account's general chat/MCP permissions or pass host tools.
func WorkerResearchTools(d Deps, u *store.User) []ai.Tool {
	if u == nil || !u.IsWorker || u.Status != store.UserActive {
		return nil
	}
	public := webTools(d, u)
	if d.Toolbox != nil {
		public = append(public, browserTool(d, u, false))
	}
	var out []ai.Tool
	for _, t := range public {
		if _, gated := requiredActionForTool(t); gated || requiresApproval(t) || t.Effect != ToolEffectRead || !workerproto.IsResearchTool(t.Name) {
			continue
		}
		out = append(out, withArgumentNormalization(withAudit(d.Store, u.ID, nil, t)))
	}
	return out
}
