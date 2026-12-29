package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestWorkerResponsesLeaseAndRollingUpgrade(t *testing.T) {
	db, owner, member := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		http.Error(w, "private provider detail", http.StatusBadRequest)
	}))
	defer upstream.Close()
	h := (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC}, llm: LLMConfig{
		Model: "gpt-6.1-sol", BaseURL: upstream.URL, OpenAIAPI: "responses",
	}}).Handler()
	worker, _, err := db.CreateWorker(ctx, "升级中", owner.ID)
	must(err)
	agent, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: worker.ID, RequestedBy: owner.ID, Title: "AI 任务", Priority: "high"})
	must(err)
	legacy := newTeamClient(t, db, worker)
	legacy.h = h
	const next = "/api/worker/next?engine=codex"
	for _, path := range []string{next, "/api/worker/next?engine=claude", "/api/worker/next?engine=builtin"} {
		if !strings.Contains(legacy.request("GET", path, "", "", 426), "更新 nbco-worker") {
			t.Error("missing upgrade hint")
		}
	}
	command, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: worker.ID, RequestedBy: owner.ID, Title: "仅执行命令",
		Executor: workerproto.ExecutorCommand, Input: json.RawMessage(`{"command":"echo fixture"}`)})
	must(err)
	var payload struct {
		Run struct {
			ID    int64
			Claim string `json:"claim_id"`
			Wire  string `json:"model_wire_api"`
		}
	}
	must(json.Unmarshal([]byte(legacy.request("GET", next, "", "", 200)), &payload))
	if payload.Run.ID != command.ID || payload.Run.Wire != "" {
		t.Fatal("a command cannot require an agent or consume the preceding agent run")
	}
	row, err := db.WorkerRunByID(ctx, agent.ID)
	must(err)
	if row.Attempts != 0 || row.Status != store.WorkerRunQueued {
		t.Fatalf("lost an agent attempt: %s, %d", row.Status, row.Attempts)
	}
	_, err = db.CancelWorkerRun(ctx, command.ID, owner.ID, true, "test")
	must(err)
	must(json.Unmarshal([]byte(legacy.request("GET", next+"&responses=v1", "", "", 200)), &payload))
	if payload.Run.ID != agent.ID || payload.Run.Wire != "responses" {
		t.Fatal("Codex reviewer did not negotiate the native protocol")
	}

	const body = `{"input":[{"type":"message","role":"user","content":"test"}],"tools":[{"type":"function","name":"report_worker_assessment"}]}`
	const native = workerproto.ManagedResponsesPath
	user := newTeamClient(t, db, member)
	user.h = h
	user.request("POST", native, body, "user", 403)
	legacy.request("POST", native, body, "no-claim", 400)
	post := func(path, claim, raw string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+legacy.token)
		req.Header.Set("X-Nbco-Run-Id", fmt.Sprint(agent.ID))
		req.Header.Set("X-Nbco-Claim-Id", claim)
		req.Header.Set("Idempotency-Key", "same-turn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("protocol %s returned %d, want %d", path, rec.Code, want)
		}
		return rec.Body.String()
	}
	claim := payload.Run.Claim
	post(native, "stale", body, 409)
	for _, raw := range []string{
		strings.Replace(body, "function", "web_search", 1),
		strings.Replace(body, "message", "item_reference", 1),
		strings.Replace(body, "{", `{"previous_response_id":"test",`, 1),
		strings.Replace(body, "{", `{"model":"other",`, 1),
		strings.Replace(body, "{", `{"store":true,`, 1),
		`{"messages":[{"role":"user","content":"test"}]}`,
	} {
		post(native, claim, raw, 400)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatal("invalid request reached the provider")
	}
	for range 2 {
		raw := post(native, claim, body, 400)
		if strings.Contains(raw, "private provider detail") || !strings.Contains(raw, "HTTP 400") {
			t.Fatal("unsanitized upstream error")
		}
	}
	post("/api/worker/llm", claim, body, 409)
	post(native, claim, strings.Replace(body, "test", "other", 1), 409)
	_, err = db.CancelWorkerRun(ctx, agent.ID, owner.ID, true, "test")
	must(err)
	post(native, claim, body, 409)
	if upstreamCalls.Load() != 1 {
		t.Fatal("unexpected upstream replay")
	}
}

func TestWorkerModelCancellationDropsLateCommand(t *testing.T) {
	db, owner, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	w, _, err := db.CreateWorker(ctx, "执行取消", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: w.ID, RequestedBy: owner.ID, Title: "等待取消"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimNextWorkerRun(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	api := newTeamClient(t, db, w)
	up := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if _, err := db.CancelWorkerRun(ctx, run.ID, owner.ID, true, "cancel while waiting"); err != nil {
			t.Error(err)
		}
		_, _ = rw.Write([]byte(`{"status":"completed","output":[{"type":"function_call","call_id":"late","name":"run_command","arguments":"{}"}]}`))
	}))
	defer up.Close()
	api.h = (&Server{store: db, llm: LLMConfig{Model: "gpt-6.3-astra", OpenAIAPI: "responses", BaseURL: up.URL}}).Handler()
	r := httptest.NewRequest(http.MethodPost, workerproto.ManagedResponsesPath, strings.NewReader(`{"input":[{"type":"message","role":"user","content":"test"}],"tools":[{"type":"function","name":"run_command"}]}`))
	r.Header.Set("Authorization", "Bearer "+api.token)
	r.Header.Set("Idempotency-Key", "late-call")
	r.Header.Set("X-Nbco-Run-Id", fmt.Sprint(run.ID))
	r.Header.Set("X-Nbco-Claim-Id", claimed.ClaimID)
	rec := httptest.NewRecorder()
	api.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "run_command") {
		t.Fatalf("cancelled worker received model result: %d", rec.Code)
	}
}

func TestOnlyValidRunHeartbeatRefreshesWorkerPresence(t *testing.T) {
	db, owner, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	w, _, err := db.CreateWorker(ctx, "轮询工作机", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: w.ID, RequestedBy: owner.ID, Title: "长任务"}); err != nil {
		t.Fatal(err)
	}
	run, err := db.ClaimNextWorkerRun(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := newTeamClient(t, db, w)
	_, err = db.Pool().Exec(ctx, `UPDATE users SET worker_last_seen=now()-interval '10 minutes' WHERE id=$1`, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, claim := range []string{"expired", run.ClaimID} {
		body := fmt.Sprintf(`{"run_id":%d,"claim_id":%q}`, run.ID, claim)
		c.request("POST", "/api/worker/heartbeat", body, "", []int{409, 200}[i])
		worker, err := db.UserByID(ctx, w.ID)
		if err != nil || worker.WorkerRecentlyActive(time.Now()) != (i == 1) {
			t.Fatalf("presence mismatch at heartbeat %d: %v", i, err)
		}
	}
}
