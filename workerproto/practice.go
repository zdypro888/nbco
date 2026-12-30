package workerproto

// EngineBuiltin runs both the agent and its reviewer through the hub.
// CLI agents may report only the reviewer call to that endpoint.
const EngineBuiltin = "builtin"

// Practice carries one complete, reviewed project procedure. The worker
// never receives the original task, any reviewer notes or experiment data.
type Practice struct {
	ID      int64  `json:"id"`
	Version int    `json:"version"`
	Text    string `json:"text"`
}

// SkillReference is an optional method snapshot for this claim. Only the
// title, trigger and summary are shown before the agent chooses to read it.
type SkillReference struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Trigger string `json:"trigger"`
	Summary string `json:"summary"`
	Text    string `json:"text"`
}
