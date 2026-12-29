package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zdypro888/nbco/gateway/httpapi"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func openWorkerHTTPStore(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NBCO_TEST_PG_DSN not set")
	}
	t.Setenv("HOME", t.TempDir())
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	admin, err := pgx.Connect(ctx, dsn)
	must(err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema := fmt.Sprintf("nbco_worker_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
	must(err)
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		must(err)
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := store.Open(ctx, dsn)
	must(err)
	t.Cleanup(db.Close)
	return db
}

// Exercise the real client, HTTP handlers, file store, and database together.
// Only the upstream text model is scripted. Keep the worker home and schema
// private so this test can't pick up an existing workspace or queued run.
func TestBuiltinMaterialDeliveryThroughHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := openWorkerHTTPStore(t, ctx)
	owner, err := db.CreateUser(ctx, "经理", true, store.Identity{Provider: "api", ExternalID: "owner", ChatRef: "api:owner"})
	must(err)
	token, err := db.IssueAPIToken(ctx, owner.ID)
	must(err)
	person, code, err := db.CreateWorker(ctx, "交付助手", owner.ID)
	must(err)

	model := &fakeHub{script: []chatMessage{
		callTool("format", "run_command", `{"command":"cat .nbco-task/current/attachments/* > .nbco-task/current/artifacts/report.txt"}`),
		callTool("submit", "task_done", `{"summary":"已整理交付清单并附报告","structured_result":{"knowledge":[],"entities":[],"rules":[],"skills":[],"questions":[]}}`),
	}}
	respond := model.handler(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected provider path %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		r.URL.Path = "/api/worker/llm"
		respond.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	hub := notify.NewHubWithInbox(db, "")
	llm := httpapi.LLMConfig{Provider: "openai", BaseURL: upstream.URL + "/v1", APIKey: "fixture", Model: "local-model", TimeoutMS: 3000}
	server := httpapi.New(db, nil, tools.Deps{Store: db, TZ: time.UTC, Notifier: hub}, nil, llm, t.TempDir(), t.TempDir(), "", nil)
	host := httptest.NewServer(server.Handler())
	defer host.Close()
	bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
	must(err)
	if bound.WorkerID != person.ID || bound.Token == "" {
		t.Fatal("worker was not bound")
	}
	cfg := Config{Server: host.URL, Token: bound.Token, WorkerID: bound.WorkerID, WorkerName: bound.WorkerName, Engine: engineBuiltin}
	rt, err := checkWorkerRuntime(ctx, cfg)
	must(err)
	if rt == nil || rt.Model != "local-model" || rt.BaseURL != host.URL+"/api/worker/llm" || rt.Source != "central" {
		t.Fatal("builtin settings must use the hub endpoint and its current model")
	}

	request := func(path, contentType string, body io.Reader) []byte {
		t.Helper()
		method := "POST"
		if body == nil {
			method = "GET"
		}
		r, err := http.NewRequestWithContext(ctx, method, host.URL+path, body)
		must(err)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", contentType)
		r.Header.Set("Idempotency-Key", fmt.Sprintf("case-%d", time.Now().UnixNano()))
		res, err := host.Client().Do(r)
		must(err)
		defer res.Body.Close()
		result, err := io.ReadAll(res.Body)
		must(err)
		if res.StatusCode != 200 {
			t.Fatalf("%s returned %d", path, res.StatusCode)
		}
		return result
	}
	const content = "周五前交付样稿。"
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	file, err := writer.CreateFormFile("file", "清单.txt")
	must(err)
	_, err = io.WriteString(file, content)
	must(err)
	must(writer.Close())
	var uploaded struct{ File struct{ ID int64 } }
	must(json.Unmarshal(request("/api/files", writer.FormDataContentType(), &upload), &uploaded))
	var queued struct {
		Status string
		Data   struct {
			TaskID int64 `json:"task_id"`
		}
	}
	body := fmt.Sprintf(`{"name":"material_intake","args":{"instruction":"整理成报告","file_ids":[%d],"worker_id":%d}}`, uploaded.File.ID, person.ID)
	must(json.Unmarshal(request("/api/admin/workflows/start", "application/json", strings.NewReader(body)), &queued))
	taskID := queued.Data.TaskID
	if queued.Status != "accepted" || taskID <= 0 {
		t.Fatalf("not queued: %+v", queued)
	}
	worker := newWorker(cfg)
	ran, err := worker.RunOnce(ctx)
	must(err)
	if !ran {
		t.Fatal("worker did not receive the task")
	}
	task, err := db.TaskByID(ctx, taskID)
	must(err)
	if task.Status != store.TaskDone {
		t.Fatalf("task should await review, got %s", task.Status)
	}
	artifacts, err := db.TaskArtifacts(ctx, taskID)
	must(err)
	if len(artifacts) != 1 {
		t.Fatalf("artifacts=%d", len(artifacts))
	}
	got := request(fmt.Sprintf("/api/files/%d", artifacts[0].File.ID), "", nil)
	if string(got) != content {
		t.Fatal("unexpected output file")
	}
	body = fmt.Sprintf(`{"task_id":%d,"expected_revision":%d}`, taskID, task.Revision)
	request("/api/tools/accept_task", "application/json", strings.NewReader(body))
	task, err = db.TaskByID(ctx, taskID)
	must(err)
	if task.Status != store.TaskAccepted {
		t.Fatalf("expected accepted, got %s", task.Status)
	}
}

func TestReworkBriefForWorkerAndSupervisor(t *testing.T) {
	const note = "🔍 验收未通过：修订清单"
	history := []string{"普通进度", note}
	task := &Run{Title: "任务", ReviewFeedback: note}
	for _, brief := range []string{buildPrompt(task, nil, history), agentTaskText(task, nil, history), taskBrief(task, nil, history)} {
		if strings.Count(brief, note) != 1 || !strings.Contains(brief, "正式验收意见") || !strings.Contains(brief, "普通进度") {
			t.Error("rework feedback must be visible exactly once for each execution mode")
		}
	}
	if brief := taskBrief(&Run{Title: "尚未验收"}, nil, history); strings.Contains(brief, "正式验收意见") || !strings.Contains(brief, note) {
		t.Error("free text was treated as a structured decision, or a legacy note was lost")
	}
}
