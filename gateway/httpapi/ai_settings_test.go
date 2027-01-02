package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestAdminModelSettingsValidateOnceAndPreserveOverrides(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	token := func(id int64) string {
		t.Helper()
		v, err := db.IssueAPIToken(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	admin, ordinary := token(boss.ID), token(member.ID)
	clear := func() {
		if _, err := db.Pool().Exec(t.Context(), `DELETE FROM kv_state WHERE key IN ($1,$2)`, store.KVAIModel, store.KVAIStreamReasoning); err != nil {
			t.Error(err)
		}
	}
	clear()
	defer clear()
	var catalogs, probes atomic.Int64
	var unavailable atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ollama/api/ps":
			probes.Add(1)
			http.NotFound(w, r)
		case "/v1/models":
			catalogs.Add(1)
			if unavailable.Load() {
				http.Error(w, "private-body", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"one"},{"id":"two"}]}`)
		default:
			t.Errorf("unknown path: %s", r.URL.Path)
		}
	}))
	defer provider.Close()
	s := &Server{store: db, llm: LLMConfig{BaseURL: provider.URL + "/v1", Provider: "openai", APIKey: "fake-model-key", Model: "default", CodexFirst: true}}
	handler := s.Handler()
	request := func(who, path, body string, want int) map[string]any {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+who)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), "fake-model-key") || strings.Contains(rec.Body.String(), "private-body") {
			t.Fatalf("status %d, expected %d at %s", rec.Code, want, path)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		return out
	}
	const path = "/api/admin/ai-settings"
	request(ordinary, path, "", 403)
	request(ordinary, path, `{"model":"one"}`, 403)
	if out := request(admin, "/api/admin/ops", "", 200); out["current_model"] != "default" || probes.Load() != 0 || catalogs.Load() != 0 {
		t.Fatal("dashboard requested remote models")
	}
	out := request(admin, path, `{"model":"two","stream_reasoning":true}`, 200)
	if out["current_model"] != "two" || out["private_chat_policy"] != "api_model_override" || out["model_list_source"] != "catalog" || out["stream_reasoning"] != true ||
		len(out["available_models"].([]any)) != 2 || len(out["loaded_models"].([]any)) != 0 || probes.Load() != 1 || catalogs.Load() != 1 {
		t.Fatalf("switch: %v", out)
	}
	request(admin, path, `{"model":"missing","stream_reasoning":false}`, 400)
	unavailable.Store(true)
	request(admin, path, `{"model":"one","stream_reasoning":false}`, 502)
	if model, stream, err := db.RuntimeAISettings(ctx); err != nil || model != "two" || stream != "1" {
		t.Fatal(model, stream, err)
	}
	out = request(admin, path, `{"stream_reasoning":false}`, 200)
	if out["current_model"] != "two" || out["stream_reasoning"] != false || out["loaded_models_error"] == nil {
		t.Fatal(out)
	}
	out = request(admin, path, `{"model":""}`, 200)
	if out["current_model"] != "default" || out["private_chat_policy"] != "codex_first" || out["stream_reasoning"] != false {
		t.Fatal(out)
	}
}
