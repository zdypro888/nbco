package tools

import (
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

// Synthetic users must never resolve to actual users, plugins or connections.
// Copy descriptive fields only, including the production argument schema.
// In particular no handler, recovery, approval or persistence callback escapes.
func EvalCatalog(u *store.User, group bool) []ai.Tool {
	ts := filterByPerm(dedupeTools(baseStaticTools(Deps{}, u)), u, nil)
	if group {
		ts = StripGroupSensitive(ts)
	}
	out := make([]ai.Tool, 0, len(ts))
	for _, t := range ts {
		out = append(out, ai.Tool{Name: t.Name, Description: t.Description, Domain: t.Domain, Effect: t.Effect, Completion: t.Completion, LoadMode: t.LoadMode, InputSchema: t.InputSchema, GroupSensitive: t.GroupSensitive, Maturity: t.Maturity})
	}
	return out
}
