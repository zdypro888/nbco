package store

import (
	"fmt"
	"strings"

	"github.com/zdypro888/ihtml/experience"
)

const SkillContentVersion = experience.SchemaVersion

var ErrInvalidSkillContent = experience.ErrInvalidProcedure

// SkillContent shares the strict stored schema with ihtml. Human-facing
// labels remain a one-way presentation concern of NBCO.
type SkillContent = experience.Procedure

func NewSkillContent(trigger, summary, procedure, constraints string) SkillContent {
	return experience.NewProcedure(trigger, summary, procedure, constraints)
}

func EncodeSkillContent(content SkillContent) (string, error) {
	// Preserve construction by older callers that omitted the version.
	if content.Version == 0 {
		content.Version = SkillContentVersion
	}
	return content.Encode()
}

func DecodeSkillContent(raw string) (SkillContent, error) {
	return experience.Decode(raw)
}

// RenderSkillContent turns the typed contract into readable instructions.
// Nothing parses this representation back into state.
func RenderSkillContent(content SkillContent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "触发条件：%s\n", content.Trigger)
	fmt.Fprintf(&b, "摘要：%s\n", content.Summary)
	fmt.Fprintf(&b, "执行方法：\n%s", content.Procedure)
	if content.Constraints != "" {
		fmt.Fprintf(&b, "\n限制与禁忌：\n%s", content.Constraints)
	}
	return b.String()
}

func SkillSearchText(content SkillContent) string {
	return content.SearchText()
}
