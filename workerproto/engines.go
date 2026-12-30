package workerproto

import (
	"encoding/json"
	"slices"
)

// These are names of locatable programs, not a list of authenticated models
// or permission to change the engine assigned by the machine operator.
const EngineDSH = "dsh"

func CLIEngines() []string { return []string{"codex", "claude", EngineDSH} }

// ReportedCLIs selects only known program names. Capability metadata can also
// contain local paths and other settings that do not belong in agent tools.
func ReportedCLIs(metadata json.RawMessage) []string {
	var m struct {
		Installed []string `json:"installed_engines"`
	}
	if json.Unmarshal(metadata, &m) != nil || m.Installed == nil {
		return nil
	}
	known := CLIEngines()
	return slices.DeleteFunc(known, func(name string) bool { return !slices.Contains(m.Installed, name) })
}
