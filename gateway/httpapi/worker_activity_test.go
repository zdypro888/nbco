package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestWorkerLiveRoutesDisableHTTPStorage(t *testing.T) {
	h := (&Server{}).Handler()
	for _, endpoint := range []struct{ method, path string }{
		{"GET", "/api/admin/workers?downloads=1&activity=1"},
		{"GET", "/api/worker/runtime?engine=builtin&responses=v1"},
		{"GET", "/api/worker/next?responses=v1"},
		{"POST", "/api/worker/llm"},
		{"POST", workerproto.ManagedResponsesPath},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(endpoint.method, endpoint.path, nil))
		if w.Code != http.StatusUnauthorized || w.Result().Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: expected private response, got %d, %q", endpoint.path, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}

func TestWorkerActivityIsScopedAndSeparatesLastUsage(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	worker, _, err := db.CreateWorker(ctx, "已连接", member.ID)
	must(err)
	cold, _, err := db.CreateWorker(ctx, "尚未连接", member.ID)
	must(err)
	_, err = db.Pool().Exec(ctx, `DELETE FROM ai_usage WHERE user_id IN ($1,$2)`, worker.ID, cold.ID)
	must(err)
	defer func() {
		if _, err := db.Pool().Exec(ctx, `DELETE FROM ai_usage WHERE user_id IN ($1,$2)`, worker.ID, cold.ID); err != nil {
			t.Error(err)
		}
	}()
	_, err = db.Pool().Exec(ctx, `DELETE FROM kv_state WHERE key=$1`, store.KVAIModel)
	must(err)
	_, err = db.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: worker.ID, Engine: "codex", Capabilities: []string{"shell"}})
	must(err)
	must(db.WorkerHeartbeat(ctx, worker.ID))
	for range 3 {
		_, err = db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: worker.ID, RequestedBy: member.ID, Title: "私有正文"})
		must(err)
	}
	if _, err := db.ClaimNextWorkerRun(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	_, err = db.Pool().Exec(ctx, `INSERT INTO ai_usage(user_id,kind,model,created_at,input_tokens,output_tokens) VALUES
 ($1,'worker_llm','gpt-6.3-astra',now()-interval '10 minutes',1,1),($1,'telegram','ignore-main',now(),1,1),
 ($2,'worker_llm','too-old',now()-interval '31 days',1,1)`, worker.ID, cold.ID)
	must(err)
	h := (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC}, llm: LLMConfig{Model: "gpt-6.1-sol", APIKey: "private-config", OpenAIAPI: "responses", BaseURL: "https://fixture.invalid"}}).Handler()
	owner, admin := newTeamClient(t, db, member), newTeamClient(t, db, boss)
	owner.h, admin.h = h, h
	const workers = "/api/admin/workers"
	const page = workers + "?activity=1&downloads=1"
	var data struct {
		Rows []struct {
			ID       int64
			Active   bool                  `json:"recently_active"`
			Update   bool                  `json:"requires_upgrade"`
			Activity *store.WorkerActivity `json:"activity"`
		} `json:"workers"`
		Routes map[string]workerModelRoute `json:"model_routes"`
	}
	if raw := owner.request("GET", page, "", "", 200); strings.Contains(raw, "gpt-") || strings.Contains(raw, `"activity"`) || !strings.Contains(raw, `"requires_upgrade":true`) {
		t.Fatal("members should see the upgrade hint but no central model data")
	}
	if raw := admin.request("GET", workers, "", "", 200); strings.Contains(raw, `"activity"`) {
		t.Fatal("normal worker picker should stay lightweight")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", page, nil)
	r.Header.Set("Authorization", "Bearer "+admin.token)
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Result().Header.Get("Cache-Control") != "no-store" {
		t.Fatal("admin dashboard should always load a fresh snapshot")
	}
	raw := w.Body.String()
	for _, private := range []string{"private-config", "fixture.invalid", "ignore-main", "too-old", "私有正文"} {
		if strings.Contains(raw, private) {
			t.Fatal("leaked task, config or wrong model")
		}
	}
	must(json.Unmarshal([]byte(raw), &data))
	if len(data.Rows) != 2 || data.Routes["builtin"].Model != "gpt-6.1-sol" {
		t.Fatal("missing current model or worker")
	}
	first, second := data.Rows[0], data.Rows[1]
	if !first.Active || !first.Update || first.Activity == nil || first.Activity.Claimed != 1 || first.Activity.Queued != 2 || first.Activity.LastModel != "gpt-6.3-astra" || first.Activity.LastUsageAt == nil {
		t.Fatalf("wrong worker summary %+v", first)
	}
	if second.Active || second.Update || second.Activity == nil || second.Activity.LastUsageAt != nil {
		t.Fatal("unreported worker needs its own empty state")
	}
	_, err = db.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: worker.ID, Engine: "codex", Capabilities: []string{workerproto.ResponsesCapability}})
	must(err)
	if strings.Contains(admin.request("GET", page, "", "", 200), `"requires_upgrade":true`) {
		t.Fatal("upgrade hint persisted after a new report")
	}
}
