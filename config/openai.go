package config

import "github.com/zdypro888/ihtml/modelcap"

// OpenAIReasoningEffort maps an explicit opt-out to the minimum supported by
// these models. A gateway may assign different capabilities to a custom alias.
func OpenAIReasoningEffort(model, effort string) string {
	return modelcap.OpenAI(model).Effort(effort)
}
