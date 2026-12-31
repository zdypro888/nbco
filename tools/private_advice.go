package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

// Attribute usage to the actor while keeping the display name out of the
// subcall. Only typed, bounded outputs can reach the private preview.
func privateAdvice(ctx context.Context, d Deps, u *store.User, purpose, prompt string, input, output any) bool {
	if d.SubcallAI == nil {
		return false
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return false
	}
	raw, err := d.SubcallAI(ctx, &store.User{ID: u.ID}, SubcallRequest{Purpose: purpose, Prompt: prompt + string(payload), MaxOutputTokens: 550, JSONOutput: true, Reasoning: ai.ReasoningDisabled})
	if err != nil || len(raw) > 4096 || !json.Valid([]byte(raw)) {
		return false
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(output) == nil
}
