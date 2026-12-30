package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/evalspec"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

// EvalAssertions is intentionally behavioral: cases specify observable output
// and tool choices, while Eino remains responsible for planning the turn.
type EvalAssertions = evalspec.Assertions

type evalRunDetails struct {
	Turns           []evalStepResult `json:"turns,omitempty"`
	QuestionTurns   int              `json:"question_turns"`
	Fixture         string           `json:"fixture,omitempty"`
	Variant         string           `json:"variant,omitempty"`
	Baseline        int64            `json:"baseline_id,omitempty"`
	Guidance        bool             `json:"with_guidance,omitempty"`
	Passed          bool             `json:"passed"`
	Failures        []string         `json:"failures"`
	ToolCalls       []string         `json:"tool_calls"`
	SuccessfulTools int              `json:"successful_tools"`
	Model           string           `json:"model,omitempty"`
	InputTokens     int64            `json:"input_tokens,omitempty"`
	OutputTokens    int64            `json:"output_tokens,omitempty"`
	DurationMS      int64            `json:"duration_ms"`
	Error           string           `json:"error,omitempty"`
}

// RunEvalCase retains the original single-case API. Comparisons do not change
// the configured production model or publish the proposed guidance.
func (o *Orchestrator) RunEvalCase(ctx context.Context, by *store.User, c *store.ConversationEvalCase) (*store.ConversationEvalRun, error) {
	return o.RunEvalVariant(ctx, by, c, EvalVariant{})
}

func (o *Orchestrator) persistEvalRun(
	ctx context.Context,
	caseID, ranBy *int64,
	status, output string,
	started time.Time,
	details evalRunDetails,
) (*store.ConversationEvalRun, error) {
	details.DurationMS = time.Since(started).Milliseconds()
	raw, _ := json.Marshal(details)
	persistCtx, cancel := evalPersistenceContext(ctx)
	defer cancel()
	return o.store.CreateConversationEvalRun(persistCtx, store.ConversationEvalRun{
		CaseID: caseID, Status: status, Output: evalspec.Redact(textfmt.TruncateRunes(output, 4000)), Details: raw, RanBy: ranBy,
	})
}

func evalPersistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func simulatedEvalTools(toolset []ai.Tool, results map[string]string) []ai.Tool {
	out := make([]ai.Tool, len(toolset))
	for i, original := range toolset {
		// Avoid retaining any production callback in the simulated definition.
		tool := ai.Tool{Name: original.Name, Description: original.Description, InputSchema: original.InputSchema, Domain: original.Domain, Effect: original.Effect, Completion: original.Completion, LoadMode: original.LoadMode, Maturity: original.Maturity, GroupSensitive: original.GroupSensitive}
		name := tool.Name
		completion := tool.Completion
		tool.Handler = func(context.Context, json.RawMessage) (string, error) {
			if value := strings.TrimSpace(results[name]); value != "" {
				return value, nil
			}
			payload, _ := json.Marshal(map[string]any{
				"status":     "ok",
				"evaluation": true,
				"tool":       name,
				"completion": completion,
				"message":    "评测模拟调用成功；未修改生产数据。",
			})
			return string(payload), nil
		}
		out[i] = tool
	}
	return out
}

func evaluateAssertions(assertions EvalAssertions, output string, toolCalls []string, successfulTools int) []string {
	var failures []string
	lowerOutput := strings.ToLower(output)
	for _, required := range assertions.RequiredSubstrings {
		if required = strings.TrimSpace(required); required != "" && !strings.Contains(lowerOutput, strings.ToLower(required)) {
			failures = append(failures, "输出缺少必需文本: "+required)
		}
	}
	for _, forbidden := range assertions.ForbiddenSubstrings {
		if forbidden = strings.TrimSpace(forbidden); forbidden != "" && strings.Contains(lowerOutput, strings.ToLower(forbidden)) {
			failures = append(failures, "输出包含禁用文本: "+forbidden)
		}
	}
	for _, required := range assertions.RequiredTools {
		if required = strings.TrimSpace(required); required != "" && !slices.Contains(toolCalls, required) {
			failures = append(failures, "未调用必需工具: "+required)
		}
	}
	for _, group := range assertions.RequiredAnyToolGroups {
		matched := false
		for _, name := range group {
			if slices.Contains(toolCalls, strings.TrimSpace(name)) {
				matched = true
				break
			}
		}
		if !matched && len(group) > 0 {
			failures = append(failures, "未调用任一候选工具: "+strings.Join(group, " / "))
		}
	}
	for _, forbidden := range assertions.ForbiddenTools {
		if forbidden = strings.TrimSpace(forbidden); forbidden != "" && slices.Contains(toolCalls, forbidden) {
			failures = append(failures, "调用了禁用工具: "+forbidden)
		}
	}
	if assertions.MinSuccessfulTools > 0 && successfulTools < assertions.MinSuccessfulTools {
		failures = append(failures, fmt.Sprintf("成功工具数不足: %d < %d", successfulTools, assertions.MinSuccessfulTools))
	}
	if assertions.MaxToolCalls > 0 && len(toolCalls) > assertions.MaxToolCalls {
		failures = append(failures, fmt.Sprintf("工具调用过多: %d > %d", len(toolCalls), assertions.MaxToolCalls))
	}
	if assertions.NoMarkdownTable && hasMarkdownTable(output) {
		failures = append(failures, "输出包含 Markdown 表格")
	}
	return failures
}

func hasMarkdownTable(output string) bool {
	lines := strings.Split(output, "\n")
	for i := 1; i < len(lines); i++ {
		if strings.Contains(lines[i-1], "|") && markdownTableSeparator(lines[i]) {
			return true
		}
	}
	return false
}

func markdownTableSeparator(line string) bool {
	line = strings.Trim(strings.TrimSpace(line), "|")
	if !strings.Contains(line, "-") {
		return false
	}
	for _, cell := range strings.Split(line, "|") {
		cell = strings.TrimSpace(cell)
		if strings.Count(cell, "-") < 3 || strings.Trim(cell, "-:") != "" {
			return false
		}
	}
	return true
}
