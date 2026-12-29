package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/gateway/httpapi"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestResponsesRejectsPartialOrAmbiguousCommands(t *testing.T) {
	call := `{"type":"function_call","id":"item","call_id":"call","name":"run_command","arguments":"{\"command\":\"echo fixture\"}"}`
	good := `{"status":"completed","output":[` + call + `]}`
	msg, err := decodeResponsesReply(strings.NewReader(good), nil)
	if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call" {
		t.Fatal("must use call_id rather than the response item ID", err)
	}
	for name, raw := range map[string]string{
		"truncated":           good[:len(good)-1],
		"incomplete":          strings.Replace(good, "completed", "incomplete", 1),
		"error":               strings.Replace(good, `"status"`, `"error":{"message":"private"},"status"`, 1),
		"no call ID":          strings.Replace(good, `"call"`, `""`, 1),
		"malformed arguments": strings.Replace(good, "echo fixture\\\"}", "oops", 1),
		"partial item":        strings.Replace(good, `"type"`, `"status":"in_progress","type"`, 1),
		"multiple calls":      strings.Replace(good, call, call+","+call, 1),
		"other output":        strings.Replace(good, call, call+`,{"type":"unsupported"}`, 1),
		"refusal":             strings.Replace(good, call, call+`,{"type":"message","content":[{"type":"refusal"}]}`, 1),
		"extra JSON":          good + "{}",
		"reasoning only":      `{"status":"completed","output":[{"type":"reasoning","encrypted_content":"private"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			msg, err := decodeResponsesReply(strings.NewReader(raw), nil)
			if !errors.Is(err, errInvalidResponse) || !permanentModelError(err) || len(msg.ToolCalls) > 0 || strings.Contains(err.Error(), "private") {
				t.Fatalf("should stop without acting or echoing model data, got %v", err)
			}
		})
	}
	if _, err := decodeResponsesReply(strings.NewReader(good), []chatMessage{{Role: "tool", ToolCallID: "call"}}); !errors.Is(err, errInvalidResponse) {
		t.Fatal("must reject an already answered tool call")
	}
}

// Simulate losing the first response between the real hub and the worker.
// A command, its result, an independent review and usage records cross the
// real HTTP + PostgreSQL boundary. Only the upstream model is scripted.
func TestWorkerResponsesDeliveryAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := openWorkerHTTPStore(t, ctx)
	owner, err := db.CreateUser(ctx, "调度", true, store.Identity{Provider: "api", ExternalID: "owner", ChatRef: "api:owner"})
	must(err)
	user, code, err := db.CreateWorker(ctx, "内置工作机", owner.ID)
	must(err)
	const model = "gpt-6.1-sol"
	must(db.SetKV(ctx, store.KVAIModel, model))

	var calls, requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-upstream" ||
			r.Header.Get("X-Nbco-Claim-Id") != "" || r.Header.Get("X-Nbco-Run-Id") != "" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("wrong upstream route or forwarded a worker credential")
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model         string
			Store, Stream *bool
			Parallel      *bool `json:"parallel_tool_calls"`
			Budget        int   `json:"max_output_tokens"`
			Reasoning     struct{ Effort string }
			Input         []map[string]any
			Tools         []map[string]any
		}
		if json.Unmarshal(raw, &req) != nil || req.Model != model || req.Store == nil || *req.Store || req.Stream == nil || *req.Stream ||
			req.Parallel == nil || *req.Parallel || req.Budget != 6400 || req.Reasoning.Effort != "medium" ||
			len(req.Input) < 2 || len(req.Tools) == 0 || req.Tools[0]["strict"] != false || req.Tools[0]["type"] != "function" ||
			req.Tools[0]["function"] != nil || req.Tools[0]["parameters"] == nil || strings.Contains(string(raw), `"messages":`) {
			t.Error("unexpected Responses payload")
			http.Error(w, "invalid request", 400)
			return
		}
		var name, args string
		step := calls.Add(1)
		switch step {
		case 1:
			if req.Tools[0]["name"] != "run_command" || req.Input[0]["role"] != "system" || req.Input[1]["role"] != "user" {
				t.Error("missing tool or task")
			}
			name, args = "run_command", `{"command":"echo verified-result"}`
		case 2:
			if len(req.Input) != 6 || req.Input[2]["encrypted_content"] != "opaque-private" ||
				req.Input[3]["phase"] != "commentary" || req.Input[4]["call_id"] != "call-1" ||
				req.Input[5]["type"] != "function_call_output" || req.Input[5]["call_id"] != "call-1" ||
				!strings.Contains(fmt.Sprint(req.Input[5]["output"]), "verified-result") {
				t.Error("native reasoning, message, call or matching result lost")
			}
			name, args = "task_done", `{"summary":"已验证输出"}`
		case 3:
			if req.Tools[0]["name"] != "report_worker_assessment" || len(req.Input) != 2 ||
				strings.Contains(string(raw), "opaque-private") || !strings.Contains(string(raw), "verified-result") {
				t.Error("reviewer lost evidence or received private reasoning")
			}
			name, args = "report_worker_assessment", `{"status":"pass","reason":"执行结果已确认","signature":"ok","guidance":""}`
		default:
			t.Error("unexpected repeated upstream call")
			http.Error(w, "unexpected", 400)
			return
		}
		out := []any{
			map[string]any{"type": "reasoning", "id": "rs", "summary": []any{}, "encrypted_content": "opaque-private"},
			map[string]any{"type": "message", "phase": "commentary", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "检查中"}}},
			map[string]any{"type": "function_call", "status": "completed", "id": fmt.Sprintf("item-%d", step), "call_id": fmt.Sprintf("call-%d", step), "name": name, "arguments": args},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": out, "usage": map[string]int{"input_tokens": 17, "output_tokens": 9}})
	}))
	defer upstream.Close()
	llm := httpapi.LLMConfig{Provider: "openai", OpenAIAPI: "responses", Model: "default", BaseURL: upstream.URL + "/v1", APIKey: "test-upstream", MaxCompletionTokens: 6400, ReasoningEffort: "medium"}
	h := httpapi.New(db, nil, tools.Deps{Store: db, TZ: time.UTC}, nil, llm, t.TempDir(), t.TempDir(), "", nil).Handler()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == workerproto.ManagedResponsesPath && requests.Add(1) == 1 {
			record := httptest.NewRecorder()
			h.ServeHTTP(record, r)
			if record.Code != 200 {
				t.Errorf("initial upstream call failed: %d", record.Code)
			}
			http.Error(w, "lost reply", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer host.Close()
	bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
	must(err)
	cfg := Config{Server: host.URL, Token: bound.Token, WorkerID: user.ID, WorkerName: user.Name, Engine: engineBuiltin}
	rt, err := checkWorkerRuntime(ctx, cfg)
	must(err)
	if rt.WireAPI != "responses" || rt.Model != model || rt.BaseURL != host.URL+workerproto.ManagedResponsesPath || calls.Load() != 0 {
		t.Fatal("doctor must show the runtime without using tokens")
	}
	run, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: user.ID, RequestedBy: owner.ID, Executor: workerproto.ExecutorAgent, Title: "检查输出"})
	must(err)
	oldBackoff := agentRetryBackoff
	agentRetryBackoff = []time.Duration{time.Millisecond}
	defer func() { agentRetryBackoff = oldBackoff }()
	ok, err := newWorker(cfg).RunOnce(ctx)
	must(err)
	got, err := db.WorkerRunByID(ctx, run.ID)
	must(err)
	if !ok || requests.Load() != 4 || calls.Load() != 3 || got.Status != store.WorkerRunCompleted || got.Summary != "已验证输出" || got.Attempts != 1 {
		t.Fatalf("ran=%v, status=%s, attempts=%d, upstream=%d, worker=%d, error=%s", ok, got.Status, got.Attempts, calls.Load(), requests.Load(), got.LastError)
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		var n, in, out int
		must(db.Pool().QueryRow(ctx, `SELECT count(*), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0)
			FROM ai_usage u JOIN worker_run_attempts a ON a.id=u.worker_attempt_id WHERE a.run_id=$1 AND u.model=$2`, run.ID, model).Scan(&n, &in, &out))
		if n == 3 && in == 51 && out == 27 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("incorrect usage calls=%d tokens=%d/%d", n, in, out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestResponsesLongHistoryKeepsWholeTurns(t *testing.T) {
	history := []chatMessage{{Role: "system", Content: "system"}, {Role: "user", Content: "task"}}
	for i := range 6 {
		id := fmt.Sprintf("call-%d", i)
		raw, _ := json.Marshal(map[string]any{"type": "reasoning", "encrypted_content": strings.Repeat("x", 300<<10)})
		call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": id})
		history = append(history, chatMessage{Role: "assistant", output: []json.RawMessage{raw, call}}, chatMessage{Role: "tool", ToolCallID: id, Content: "ok"})
	}
	short := compactResponsesHistory(history)
	if len(short) != 9 || short[0].Content != "system" || short[1].Content != "task" || short[2].Role != "user" {
		t.Fatal("should keep task, compact marker and last three turns")
	}
	raw, err := encodeResponsesRequest(short, agentTools)
	if err != nil || len(raw) > 1<<20 || strings.Contains(string(raw), "call-2") || strings.Count(string(raw), "call-3") != 2 || strings.Count(string(raw), "call-5") != 2 {
		t.Fatal("split call from its result or lost the latest turn")
	}
	if evidence := builtinAgentEvidence(short); strings.Contains(evidence, "encrypted_content") || strings.Contains(evidence, "call-2") {
		t.Fatal("private context exposed to reviewer")
	}
	// A repeated call must stay blocked even after successive compactions.
	short = compactResponsesHistory(append(short, short[len(short)-2:]...))
	for _, id := range []string{"call-0", "call-3", "call-5", "fresh"} {
		body := fmt.Sprintf(`{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":"run_command","arguments":"{}"}]}`, id)
		_, err := decodeResponsesReply(strings.NewReader(body), short)
		if id == "fresh" && err != nil || id != "fresh" && !errors.Is(err, errInvalidResponse) {
			t.Fatalf("unexpected replay decision for %s: %v", id, err)
		}
	}
	if _, err := encodeResponsesRequest([]chatMessage{{Role: "user", Content: strings.Repeat("x", 4<<20)}}, agentTools); !permanentModelError(err) {
		t.Fatal("oversized input must stop before upload")
	}
}
