package config

import "strings"

// OpenAIReasoningEffort maps an explicit opt-out to the minimum supported by
// these models. A gateway may assign different capabilities to a custom alias.
func OpenAIReasoningEffort(model, effort string) string {
	switch strings.TrimSpace(model) {
	case "gpt-6-astra", "gpt-6.1-sol", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.3-astra":
		if strings.EqualFold(strings.TrimSpace(effort), "none") {
			return "low"
		}
	}
	return effort
}
