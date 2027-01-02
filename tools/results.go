package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
)

// Paginated JSON reads must advance by complete rows that fit inside the
// tool result, not by the original database limit. Include JSON escaping.
func toolRowsWithinBudget[T any](rows []T, overhead int) int {
	remaining := toolOutputLimit - overhead
	for i, row := range rows {
		encoded, err := json.Marshal(row)
		remaining -= utf8.RuneCount(encoded) + 1
		if err != nil || remaining < 0 {
			return i
		}
	}
	return len(rows)
}

// ToolResultEnvelope is the machine-readable lifecycle returned by generic
// tool boundaries. The message remains suitable for model and UI display; the
// status fields let audit code reason about effects without parsing prose.
type ToolResultEnvelope struct {
	Status     string            `json:"status"`
	ErrorType  string            `json:"error_type,omitempty"`
	Completion ai.ToolCompletion `json:"completion,omitempty"`
	Message    string            `json:"message"`
	Data       json.RawMessage   `json:"data,omitempty"`
}

type maintenanceTargetsKey struct{}

// WithMaintenanceTargets bounds writes to the objects actually loaded into
// this closed tool set. It narrows existing permissions, never grants them.
func WithMaintenanceTargets(ctx context.Context, ids []int64) context.Context {
	return context.WithValue(ctx, maintenanceTargetsKey{}, slices.Clone(ids))
}

func maintenanceTargetAllowed(ctx context.Context, id int64) bool {
	ids, limited := ctx.Value(maintenanceTargetsKey{}).([]int64)
	return !limited || slices.Contains(ids, id)
}

type resultDataKey struct{}

// WithResultData requests machine-readable references in the same result
// that is persisted for retries. Chat clients keep their existing prose.
func WithResultData(ctx context.Context) context.Context {
	return context.WithValue(ctx, resultDataKey{}, true)
}

func completedToolResult(ctx context.Context, message string, data map[string]any) string {
	if ctx.Value(resultDataKey{}) != true {
		return message
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return message
	}
	return encodeToolResult(ToolResultEnvelope{Status: "succeeded", Message: message, Data: raw})
}

const toolResultStatusPendingApproval = "pending_approval"

func rejectedToolResult(errorType, message string) string {
	return encodeToolResult(ToolResultEnvelope{
		Status:    "rejected",
		ErrorType: strings.TrimSpace(errorType),
		Message:   strings.TrimSpace(message),
	})
}

func asynchronousAcceptedResult(message string) string {
	return encodeToolResult(ToolResultEnvelope{
		Status:     "accepted",
		Completion: ai.ToolCompletionAsynchronous,
		Message:    strings.TrimSpace(message),
	})
}

func acceptedTaskResult(ctx context.Context, taskID int64, message string) string {
	if ctx.Value(resultDataKey{}) != true {
		return asynchronousAcceptedResult(message)
	}
	data, _ := json.Marshal(map[string]int64{"task_id": taskID})
	return encodeToolResult(ToolResultEnvelope{
		Status: "accepted", Completion: ai.ToolCompletionAsynchronous,
		Message: strings.TrimSpace(message), Data: data,
	})
}

func invalidToolArgumentsResult(err error) string {
	message := "工具参数不符合输入 schema。"
	if err != nil {
		message = strings.TrimSpace(err.Error())
		if runes := []rune(message); len(runes) > 600 {
			message = string(runes[:600]) + "…"
		}
	}
	return rejectedToolResult("invalid_arguments", message)
}

func pendingApprovalResult(message string) string {
	return encodeToolResult(ToolResultEnvelope{
		Status:  toolResultStatusPendingApproval,
		Message: strings.TrimSpace(message),
	})
}

func encodeToolResult(result ToolResultEnvelope) string {
	raw, _ := json.Marshal(result)
	return string(raw)
}

// ParseToolResult decodes lifecycle-aware results. Plain-text results remain
// valid tool output and return ok=false.
func ParseToolResult(result string) (envelope ToolResultEnvelope, ok bool) {
	if json.Unmarshal([]byte(strings.TrimSpace(result)), &envelope) != nil || envelope.Status == "" {
		return ToolResultEnvelope{}, false
	}
	return envelope, true
}

func ToolResultAccepted(result string) bool {
	envelope, ok := ParseToolResult(result)
	return ok && envelope.Status == "accepted" && envelope.Completion == ai.ToolCompletionAsynchronous
}

// ToolResultRejected reports machine-readable boundary rejections.
func ToolResultRejected(result string) bool {
	envelope, ok := ParseToolResult(result)
	return ok && envelope.Status == "rejected"
}

// ToolResultPendingApproval reports a durable two-turn approval boundary.
// Callers classify the structured lifecycle instead of parsing human wording.
func ToolResultPendingApproval(result string) bool {
	envelope, ok := ParseToolResult(result)
	return ok && envelope.Status == toolResultStatusPendingApproval
}
