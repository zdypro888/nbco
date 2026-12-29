package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerproto"
)

func TestWorkerRoutesFollowRuntimeModel(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	reset := func() {
		if _, err := db.Pool().Exec(ctx, `DELETE FROM kv_state WHERE key=$1`, store.KVAIModel); err != nil {
			t.Error(err)
		}
	}
	reset()
	defer reset()
	worker, _, err := db.CreateWorker(ctx, "route-test", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	admin, user, client := newTeamClient(t, db, boss), newTeamClient(t, db, member), newTeamClient(t, db, worker)
	s := &Server{store: db, llm: LLMConfig{Model: "default", APIKey: "test-only-value", OpenAIAPI: "responses"}}
	admin.h, user.h, client.h = s.Handler(), s.Handler(), s.Handler()
	const workers = "/api/admin/workers"
	const builtin = "/api/worker/runtime?engine=builtin"
	const codex = "/api/worker/runtime?engine=codex"
	routes := func() map[string]workerModelRoute {
		t.Helper()
		var page struct {
			Routes map[string]workerModelRoute `json:"model_routes"`
		}
		raw := admin.request("GET", workers, "", "", 200)
		if strings.Contains(raw, "upstream.invalid") || strings.Contains(raw, s.llm.APIKey) || json.Unmarshal([]byte(raw), &page) != nil || len(page.Routes) != 2 {
			t.Fatal("admin should receive only a description of each route")
		}
		return page.Routes
	}
	if strings.Contains(user.request("GET", workers, "", "", 200), "model_routes") {
		t.Fatal("member saw admin model configuration")
	}
	user.request("GET", builtin, "", "", 403)
	if got := routes(); got["builtin"].Configured || got["codex"].Configured {
		t.Fatal("empty base_url must disable both central model routes")
	}
	for _, path := range []string{builtin, codex} {
		if raw := client.request("GET", path, "", "", 503); !strings.Contains(raw, "ai.base_url") {
			t.Error("missing setup hint")
		}
	}
	s.llm.BaseURL = "https://upstream.invalid/v1"
	if got := routes(); !got["builtin"].Configured || !got["codex"].Configured || got["builtin"].WireAPI != "responses" || got["builtin"].RequiresResponses {
		t.Fatal("missing capabilities")
	}
	check := func(path, model, wire, endpoint string) {
		t.Helper()
		raw := client.request("GET", path, "", "", 200)
		var desc workerEngineRuntimeJSON
		if strings.Contains(raw, "upstream.invalid") || strings.Contains(raw, s.llm.APIKey) || json.Unmarshal([]byte(raw), &desc) != nil || desc.Source != "central" || desc.Model != model || desc.WireAPI != wire || desc.BaseURL != endpoint {
			t.Error("incorrect central model descriptor")
		}
	}
	check(builtin, "default", "chat_completions", "/api/worker/llm")
	check(builtin+"&responses=v1", "default", "responses", workerproto.ManagedResponsesPath)
	check(codex, "default", "responses", workerOpenAIProxyBasePath)
	for _, model := range []string{"gpt-6.1-sol", "gpt-6-astra", "gpt-6.3-astra"} {
		if err := db.SetKV(ctx, store.KVAIModel, model); err != nil {
			t.Fatal(err)
		}
		if got := routes(); !got["builtin"].Configured || !got["codex"].Configured || !got["builtin"].RequiresResponses ||
			got["builtin"].Model != model || got["codex"].Model != model {
			t.Fatalf("runtime switch to %s was ignored", model)
		}
		if raw := client.request("GET", builtin, "", "", 503); !strings.Contains(raw, "更新 nbco-worker") {
			t.Error("missing upgrade hint")
		}
		check(builtin+"&responses=v1", model, "responses", workerproto.ManagedResponsesPath)
		check(codex, model, "responses", workerOpenAIProxyBasePath)
	}
	reset()
	s.llm.Model, s.llm.OpenAIAPI = "gpt-6.3-astra", "chat_completions"
	check(builtin+"&responses=v1", s.llm.Model, "responses", workerproto.ManagedResponsesPath)
	const next = "/api/worker/next?engine=builtin"
	client.request("GET", next, "", "", http.StatusUpgradeRequired)
	client.request("GET", next+"&responses=v1", "", "", http.StatusNoContent)
	s.llm.Model = "gpt-6.3-astra-custom"
	check(builtin, s.llm.Model, "chat_completions", "/api/worker/llm")
	client.request("GET", next, "", "", http.StatusNoContent)
	s.llm.Model, s.llm.OpenAIAPI = "default", "chat_completions"
	check(builtin+"&responses=v1", "default", "chat_completions", "/api/worker/llm")
	s.llm.Provider = "claude"
	if got := routes(); !got["builtin"].Configured || got["codex"].Configured {
		t.Fatal("incorrect Claude capabilities")
	}
	client.request("GET", codex, "", "", 503)
	check(builtin, "default", "chat_completions", "/api/worker/llm")
	check(builtin+"&responses=v1", "default", "chat_completions", "/api/worker/llm")
}

func TestWorkerClaudeEndpoint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/v1/messages" || r.Method != "POST" {
			t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":"fixture","type":"message","role":"assistant","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}`)
	}))
	defer upstream.Close()
	for _, suffix := range []string{"", "/", "/v1", "/v1/"} {
		s := &Server{llm: LLMConfig{Provider: "claude", BaseURL: upstream.URL + "/tenant" + suffix}}
		status, result, err := s.callWorkerLLMClaude(t.Context(), "claude", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "ping"}}})
		if err != nil || status != 200 || !strings.Contains(string(result), "OK") {
			t.Errorf("status=%d err=%v", status, err)
		}
	}
}
