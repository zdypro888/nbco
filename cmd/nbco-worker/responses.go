package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// A model rejection or a complete but unusable reply would be replayed from
// the same cache entry. Network failures can still retry with the original ID.
var errInvalidResponse = errors.New("模型未返回可执行的完整结果")

func permanentModelError(err error) bool {
	var status *httpStatusError
	return errors.Is(err, errInvalidResponse) ||
		(errors.As(err, &status) && status.Code >= 400 && status.Code < 500 &&
			status.Code != http.StatusRequestTimeout && status.Code != http.StatusTooManyRequests)
}

// Encrypted reasoning is not part of the visible tool-output budget. Trim
// whole older turns, never split a function call from its output. Keep the
// system prompt, original task and newest turn even when they are large.
func compactResponsesHistory(msgs []chatMessage) []chatMessage {
	const budget = 1 << 20 // Leave space in the hub's 4 MiB request for task and tool text.
	total, turns := 0, 0
	for i := len(msgs) - 1; i >= 2; i-- {
		if len(msgs[i].output) == 0 {
			continue
		}
		turns++
		for _, raw := range msgs[i].output {
			total += len(raw)
		}
		if total > budget && turns > 1 {
			cut := i + 1
			for cut < len(msgs) && msgs[cut].Role == "tool" {
				cut++
			}
			seen := msgs[2].earlierCalls
			if seen == nil {
				seen = make(map[string]struct{})
			}
			for _, prev := range msgs[2:cut] {
				if prev.Role == "tool" {
					seen[prev.ToolCallID] = struct{}{}
				}
			}
			msgs[2] = chatMessage{Role: "user", Content: "早期记录已压缩，请依据最近的执行结果继续，避免重复已完成的操作。", earlierCalls: seen}
			return slices.Delete(msgs, 3, cut)
		}
	}
	return msgs
}

// The Worker owns its native Responses history. The hub never has to infer
// missing reasoning items or call IDs from old Chat Completions messages.
func encodeResponsesRequest(messages []chatMessage, tools []map[string]any) ([]byte, error) {
	input := make([]any, 0, len(messages))
	for _, msg := range messages {
		switch msg.Role {
		case "system", "user":
			input = append(input, map[string]string{"type": "message", "role": msg.Role, "content": msg.Content})
		case "assistant":
			if len(msg.output) == 0 {
				return nil, fmt.Errorf("%w，缺少原生 Responses 上下文", errInvalidResponse)
			}
			for _, item := range msg.output {
				input = append(input, item)
			}
		case "tool":
			input = append(input, map[string]string{"type": "function_call_output", "call_id": msg.ToolCallID, "output": msg.Content})
		default:
			return nil, fmt.Errorf("%w，未知消息角色", errInvalidResponse)
		}
	}

	defs := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		fn, ok := tool["function"].(map[string]any)
		if !ok || fn == nil {
			return nil, fmt.Errorf("%w，缺少本地函数定义", errInvalidResponse)
		}
		// Optional task_done fields must remain optional across both APIs.
		def := maps.Clone(fn)
		def["type"], def["strict"] = "function", false
		defs = append(defs, def)
	}
	buf, err := json.Marshal(map[string]any{"input": input, "tools": defs})
	if len(buf) > 4<<20 {
		return nil, fmt.Errorf("%w，任务或最近一轮输出超过 4 MiB，请拆分任务", errInvalidResponse)
	}
	return buf, err
}

func decodeResponsesReply(reader io.Reader, history []chatMessage) (chatMessage, error) {
	const limit = 8 << 20 // hub response cache limit
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return chatMessage{}, fmt.Errorf("读取模型响应失败: %w", err)
	}
	var reply struct {
		Status string            `json:"status"`
		Error  *json.RawMessage  `json:"error"`
		Output []json.RawMessage `json:"output"`
	}
	if len(raw) > limit || json.Unmarshal(raw, &reply) != nil || reply.Error != nil || reply.Status != "completed" {
		return chatMessage{}, fmt.Errorf("%w，请检查模型接口和输出上限", errInvalidResponse)
	}
	msg := chatMessage{Role: "assistant", output: reply.Output}
	var text []string
	for _, rawItem := range reply.Output {
		var item struct {
			Type      string `json:"type"`
			Role      string `json:"role"`
			Status    string `json:"status"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(rawItem, &item) != nil || item.Status != "" && item.Status != "completed" {
			return chatMessage{}, errInvalidResponse
		}
		switch item.Type {
		case "reasoning":
			// Opaque. Replay the original item, never feed its text to the reviewer.
		case "message":
			if item.Role != "assistant" {
				return chatMessage{}, errInvalidResponse
			}
			for _, part := range item.Content {
				if part.Type != "output_text" {
					return chatMessage{}, fmt.Errorf("%w，模型拒绝或返回了不支持的内容", errInvalidResponse)
				}
				text = append(text, part.Text)
			}
		case "function_call":
			// The hub requests parallel_tool_calls=false. Validate the entire
			// response before giving even the first command to the executor.
			args := strings.TrimSpace(item.Arguments)
			if len(msg.ToolCalls) != 0 || strings.TrimSpace(item.CallID) == "" || strings.TrimSpace(item.Name) == "" ||
				!strings.HasPrefix(args, "{") || !json.Valid([]byte(args)) {
				return chatMessage{}, fmt.Errorf("%w，工具调用缺失、并行或参数不完整", errInvalidResponse)
			}
			for _, prev := range history {
				if _, seen := prev.earlierCalls[item.CallID]; seen || prev.Role == "tool" && prev.ToolCallID == item.CallID {
					return chatMessage{}, fmt.Errorf("%w，工具调用 ID 重复", errInvalidResponse)
				}
			}
			msg.ToolCalls = append(msg.ToolCalls, toolCall{ID: item.CallID, Type: "function",
				Function: toolCallFunc{Name: item.Name, Arguments: args}})
		default:
			return chatMessage{}, fmt.Errorf("%w，无法识别输出类型", errInvalidResponse)
		}
	}
	msg.Content = strings.Join(text, "\n")
	if len(msg.ToolCalls) == 0 && strings.TrimSpace(msg.Content) == "" {
		return chatMessage{}, errInvalidResponse
	}
	return msg, nil
}
