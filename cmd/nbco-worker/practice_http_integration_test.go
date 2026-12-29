package main

import (
	"bytes"
	"context"
	"encoding/json"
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
)

// Only the provider is simulated. Exercise claim, the actual agent prompt,
// independent completion assessment, usage attribution and review over two jobs.
func TestBuiltinPracticeDeliveryThroughHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := openWorkerHTTPStore(t, ctx)
	owner, err := db.CreateUser(ctx, "经理", true, store.Identity{Provider: "api", ExternalID: "admin"})
	must(err)
	project, err := db.CreateProject(ctx, "财务组", "", owner.ID)
	must(err)
	person, code, err := db.CreateWorker(ctx, "报表助手", owner.ID)
	must(err)
	var seen atomic.Bool
	model := &fakeHub{script: []chatMessage{
		callTool("one", "task_done", `{"summary":"首期数据完整","lessons":"初稿只在审核页显示"}`),
		callTool("two", "task_done", `{"summary":"已核对本期数据","practice_used":true}`),
	}}
	respond := model.handler(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Nbco-Claim-Id") != "" || r.Header.Get("X-Nbco-Run-Id") != "" {
			t.Error("lease forwarded to model provider")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if bytes.Contains(raw, []byte("第二期报表")) && bytes.Contains(raw, []byte("run_command")) {
			for _, part := range []string{"项目经验 #", "v1", "先复核合计再对照差额", "使用本期数据"} {
				if !bytes.Contains(raw, []byte(part)) {
					t.Errorf("missing procedure fragment %s", part)
				}
			}
			if bytes.Contains(raw, []byte("初稿只在审核页显示")) {
				t.Error("proposal leaked into next task")
			}
			seen.Store(true)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.URL.Path = "/api/worker/llm"
		reply := httptest.NewRecorder()
		respond.ServeHTTP(reply, r)
		var result map[string]any
		if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil {
			t.Error(err)
			return
		}
		result["usage"] = map[string]int{"prompt_tokens": 10, "completion_tokens": 2}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer upstream.Close()
	llm := httpapi.LLMConfig{Provider: "openai", BaseURL: upstream.URL + "/v1", Model: "test-model", APIKey: "fixture", TimeoutMS: 2000}
	server := httpapi.New(db, nil, tools.Deps{Store: db, TZ: time.UTC}, nil, llm, t.TempDir(), t.TempDir(), "", nil)
	host := httptest.NewServer(server.Handler())
	defer host.Close()
	bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
	must(err)
	w := newWorker(Config{Server: host.URL, Token: bound.Token, WorkerID: person.ID, WorkerName: person.Name, Engine: engineBuiltin})
	run := func(title string) {
		t.Helper()
		task, err := db.CreateTask(ctx, &store.Task{Title: title, ProjectID: project.ID, AssignerID: owner.ID, AssigneeID: person.ID})
		must(err)
		ran, err := w.RunOnce(ctx)
		must(err)
		done, err := db.TaskByID(ctx, task.ID)
		must(err)
		if !ran || done.Status != store.TaskDone {
			t.Fatalf("not ready for review %v", done.Status)
		}
		candidates, err := db.ListLearningCandidates(ctx, "pending", "", 10)
		must(err)
		if len(candidates) != 0 {
			t.Fatalf("unreviewed lessons entered global governance: %d", len(candidates))
		}
		_, _, err = db.ReviewTask(ctx, task.ID, done.Revision, owner.ID, store.TaskOutcomeAccepted, "")
		must(err)
	}
	run("第一期报表")
	items, err := db.ListWorkerPractices(ctx, "pending", 10, 0)
	must(err)
	if len(items) != 1 || !strings.Contains(items[0].Current.Content.Procedure, "初稿") {
		t.Fatalf("missing draft %v", items)
	}
	must(db.DecideWorkerPractice(ctx, items[0].ID, owner.ID, store.PracticeDecision{Action: "publish", Revision: 1, Mode: "active",
		Content: store.NewSkillContent("报表", "交付复核", "先复核合计再对照差额", "使用本期数据")}))
	run("第二期报表")
	if !seen.Load() {
		t.Fatal("no matching agent prompt")
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		item, err := db.WorkerPracticeByID(ctx, items[0].ID)
		must(err)
		if len(item.Current.Stats) != 1 {
			t.Fatalf("missing results %+v", item.Current)
		}
		got := item.Current.Stats[0]
		if got.Accepted != 1 || got.Reported != 1 || got.Used != 1 {
			t.Fatalf("status %+v", got)
		}
		if got.TokenSamples == 1 && got.Tokens == 24 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent + independent assessment should cost 24 fixture tokens, got %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
