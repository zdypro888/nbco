package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/ai/einoengine"
	"github.com/zdypro888/nbco/config"
)

// Only the model's decisions are scripted. Use the native tool search,
// Responses wire protocol, real isolated jobs, audit storage and file library.
func TestLiveNativeDiscoveryAndRepair(t *testing.T) {
	box := liveToolbox(t)
	ctx := t.Context()
	st := openToolsTestStore(t)
	u := mkToolsUser(t, st, "author", true)
	d := Deps{Store: st, Toolbox: box, FileRoot: t.TempDir(), TZ: time.UTC}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Tools []struct {
				Name       string
				Parameters json.RawMessage
			}
			Input []struct {
				Type   string
				Output json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		visible := map[string]string{}
		for _, tl := range request.Tools {
			visible[tl.Name] = string(tl.Parameters)
		}
		recent := ""
		for _, in := range request.Input {
			if in.Type == "function_call_output" {
				recent = string(in.Output)
			}
		}
		n := calls.Add(1)
		var name, args string
		switch n {
		case 1:
			if _, ok := visible["list_capabilities"]; !ok {
				t.Error("missing discovery")
			}
			if _, ok := visible["run_code"]; ok {
				t.Error("deferred code unexpectedly preloaded")
			}
			name, args = "list_capabilities", `{"query":"Python","effect":"execute"}`
		case 2:
			if !strings.Contains(recent, "run_code") {
				t.Errorf("no code tool in user's catalog: %.240s", recent)
			}
			name, args = "tool_search", `{"query":"select:run_code"}`
		case 3:
			if !strings.Contains(visible["run_code"], "file_ids") {
				t.Errorf("schema missing: %.240s", recent)
			}
			name, args = "run_code", `{"language":"python","code":"print(missing_value)"}`
		case 4:
			if !strings.Contains(recent, "NameError") {
				t.Errorf("no program diagnostic: %.240s", recent)
			}
			name, args = "run_code", `{"language":"python","code":"from pathlib import Path\np=Path('output/check.txt')\np.write_text(str(19+23))\nassert p.read_text()=='42'\nprint('verified-42')"}`
		case 5:
			if !strings.Contains(recent, "verified-42") || !strings.Contains(recent, "file_id") {
				t.Errorf("no verified artifact: %.240s", recent)
			}
		default:
			t.Error("unexpected extra model turn")
			w.WriteHeader(400)
			return
		}
		id := fmt.Sprintf("id-%d", n)
		var item any = map[string]any{"type": "function_call", "id": "fc-" + id, "call_id": "call-" + id, "name": name, "arguments": args}
		if name == "" {
			item = map[string]any{"type": "message", "id": "final", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "verified-42", "annotations": []any{}}}}
		}
		event, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "object": "response", "created_at": 1, "status": "completed", "model": "fixture", "output": []any{item}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", event)
	}))
	defer provider.Close()
	sessions := einoengine.NewPostgresRuntimeStore(st.Pool())
	eng, err := einoengine.New(ctx, config.AIConfig{Provider: "openai", OpenAIAPI: "responses", APIKey: "fixture", BaseURL: provider.URL, Model: "fixture", MaxTurns: 8, MaxTokens: 4096}, einoengine.WithRuntimeStore(sessions))
	if err != nil {
		t.Fatal(err)
	}
	session := fmt.Sprint(time.Now().UnixNano())
	out, err := eng.RunTurn(ctx, &ai.TurnRequest{Mode: ai.TurnModeDeep, SessionID: session, InvocationScope: "turn:" + session, UserText: "验证计算并保存文件", Tools: ForUser(d, u, nil), RequireApproval: true})
	if out != nil && out.EngineSession != "" {
		defer sessions.DeleteSession(ctx, out.EngineSession)
	}
	if err != nil || out == nil || out.Text != "verified-42" || calls.Load() != 5 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
	files, _, err := st.FileLibraryPage(ctx, u.ID, time.Time{}, "check.txt", 0, 10)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	result, err := readToolInputs(ctx, d, u, []int64{files[0].ID})
	if err != nil || len(result) != 1 || string(result[0].Data) != "42" {
		t.Fatal(result, err)
	}
}
