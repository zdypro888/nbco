package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestPracticeAdminLifecycleAndLegacyClients(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	admin := newTeamClient(t, db, boss)
	user := newTeamClient(t, db, member)
	const path = "/api/admin/practices"
	user.request("GET", path, "", "", 403)
	user.request("POST", path+"/1", `{"revision":1,"action":"reject"}`, "", 403)
	admin.request("GET", path+"?status=bad", "", "", 400)
	admin.request("GET", path+"?offset=-4", "", "", 400)
	admin.request("GET", path+"/0", "", "", 404)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, _, err := db.CreateWorker(ctx, "交付员", boss.ID)
	must(err)
	p, err := db.CreateProject(ctx, "测试业务", "", boss.ID)
	must(err)
	_, err = db.CreateTask(ctx, &store.Task{ProjectID: p.ID, Title: "库存月报", AssignerID: boss.ID, AssigneeID: w.ID})
	must(err)
	r, err := db.ClaimNextWorkerRun(ctx, w.ID)
	must(err)
	_, done, _, _, err := db.CompleteWorkerRun(ctx, r.ID, w.ID, r.ClaimID, "私有结果", "先核验库存", workerproto.OutcomeSucceeded, nil, store.WorkerRunFinalization{ID: "submit", Hash: "hash"})
	must(err)
	_, _, err = db.ReviewTask(ctx, done.ID, done.Revision, boss.ID, store.TaskOutcomeAccepted, "")
	must(err)
	var page struct {
		Items []store.WorkerPractice `json:"items"`
	}
	must(json.Unmarshal([]byte(admin.request("GET", path+"?status=pending", "", "", 200)), &page))
	if len(page.Items) != 1 || page.Items[0].Worker != w.Name || page.Items[0].TaskID != done.ID {
		t.Fatalf("page %+v", page)
	}
	url := fmt.Sprintf("%s/%d", path, page.Items[0].ID)
	t.Run("suggestions are explicit private previews", func(t *testing.T) {
		checkPracticeSuggestion(t, db, boss.ID, admin, user, url)
	})
	const preview = `{"revision":1,"trigger":"月报，采购单"}`
	t.Run("trigger preview is private, scoped by the server, and excludes the source task", func(t *testing.T) {
		endpoint := url + "/preview"
		user.request("POST", endpoint, preview, "", 403)
		newTeamClient(t, db, w).request("POST", endpoint, preview, "", 403)
		admin.request("POST", endpoint, `{"revision":1,"trigger":"月报","project_id":99}`, "", 400)
		admin.request("POST", endpoint, `{"revision":1,"trigger":"月"}`, "", 400)
		admin.request("POST", endpoint, `{"trigger":"月报"}`, "", 400)
		admin.request("POST", path+"/99999999/preview", preview, "", 404)
		var got store.PracticePreview
		raw := admin.request("POST", endpoint, preview, "", 200)
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Samples == nil || len(got.Samples) != 0 ||
			len(got.Terms) != 2 || got.Terms[1] != "采购单" || strings.Contains(raw, "库存") {
			t.Fatalf("preview %s %v", raw, err)
		}
	})
	admin.request("POST", url, `{"action":"publish","mode":"active","revision":1,"project_id":99}`, "", 400)
	admin.request("POST", url, `{"action":"publish","mode":"active","revision":1}`, "", 400)
	const publish = `{"revision":1,"action":"publish","mode":"active","content":{"version":1,"summary":"库存复核","trigger":"月报","procedure":"核对来源与账期","constraints":"不得引用旧表格"}}`
	admin.request("POST", url, publish, "", 200)
	admin.request("POST", url+"/preview", preview, "", 409)
	admin.request("POST", url, publish, "", 409)
	_, err = db.CreateTask(ctx, &store.Task{ProjectID: p.ID, Title: "销售月报", AssignerID: boss.ID, AssigneeID: w.ID})
	must(err)
	run, err := db.ClaimNextWorkerRun(ctx, w.ID)
	must(err)
	lease, err := db.ActiveWorkerModelLease(ctx, run.ID, w.ID, run.ClaimID)
	must(err)
	if lease.TaskID == nil || *lease.TaskID != *run.TaskID {
		t.Fatal("wrong lease")
	}
	for _, wrong := range []int64{boss.ID, member.ID} {
		if _, err := db.ActiveWorkerModelLease(ctx, run.ID, wrong, run.ClaimID); err == nil {
			t.Fatal("cross-user attribution")
		}
	}
	must(db.ReleaseWorkerRunClaim(ctx, run.ID, w.ID, run.ClaimID))
	if _, err := db.ActiveWorkerModelLease(ctx, run.ID, w.ID, run.ClaimID); err == nil {
		t.Fatal("stale lease")
	}
	legacy := newTeamClient(t, db, w)
	raw := legacy.request("GET", "/api/worker/next?engine=builtin", "", "", 200)
	if strings.Contains(raw, "practice") || strings.Contains(raw, "核对来源与账期") {
		t.Fatal("unsupported client enrolled")
	}
	admin.request("POST", url, `{"revision":2,"action":"pause","note":"待补足验收样本"}`, "", 200)
	var paused store.WorkerPractice
	must(json.Unmarshal([]byte(admin.request("GET", url, "", "", 200)), &paused))
	if paused.Status != store.PracticePaused || len(paused.Current.Stats) > 0 || paused.Current.Version != 1 || paused.Revision != 3 || paused.UpdatedBy != boss.Name {
		t.Fatalf("paused %+v", paused)
	}
}

func TestWorkerReferenceLines(t *testing.T) {
	u := &store.User{ID: 42, IsWorker: true}
	raw, err := store.EncodeSkillContent(store.NewSkillContent("月报", "数据检查", "核验明细", "不要发布"))
	if err != nil {
		t.Fatal(err)
	}
	var ks []*store.Knowledge
	for i, tag := range []string{"scope:user:42", "scope:user:37", "scope:telegram", "RISK:HIGH", "requires:superadmin", "worker:admin", "admin_worker", "requires:admin_worker", "high_risk", "superadmin_only", "disabled"} {
		ks = append(ks, &store.Knowledge{ID: int64(i + 1), Kind: store.KnowledgeKindSkill, Active: tag != "disabled", Content: raw, Tags: []string{tag}})
	}
	got, catalog := workerReferenceLines(u, []string{"首要规则"}, ks, []string{"普通参考"}, false)
	if len(catalog) != 0 || len(got) != 3 || got[0] != "首要规则" || got[2] != "普通参考" || !strings.Contains(got[1], "#1") || !strings.Contains(got[1], "核验明细") || !strings.Contains(got[1], "不要发布") {
		t.Fatalf("wrong advice %q", got)
	}
	ks = append(ks, nil, ks[0])
	for _, admin := range []bool{false, true} {
		u.IsSuperadmin = admin
		lines, refs := workerReferenceLines(u, []string{"首要规则"}, ks, []string{"普通参考"}, true)
		if strings.Join(lines, "/") != "首要规则/普通参考" || len(refs) != 1 || refs[0].ID != 1 ||
			refs[0].Summary != "数据检查" || refs[0].Trigger != "月报" || !strings.Contains(refs[0].Text, "核验明细") || !strings.Contains(refs[0].Text, "不要发布") {
			t.Fatalf("bad catalog for admin=%t: %+v %q", admin, refs, lines)
		}
	}
	rules := make([]string, 9)
	for i := range rules {
		rules[i] = strings.Repeat("规", workerContextLineRunes)
	}
	if full, refs := workerReferenceLines(u, rules, ks, nil, true); len(full) != len(rules) || len(refs) != 0 {
		t.Fatal("reference displaced rule")
	}
	ks[0].Content, err = store.EncodeSkillContent(store.NewSkillContent("月报", "数据检查", strings.Repeat("核", 2*workerContextLineRunes), "不能截断本条限制"))
	if err != nil {
		t.Fatal(err)
	}
	for _, onDemand := range []bool{true, false} {
		if lines, refs := workerReferenceLines(u, nil, ks, nil, onDemand); len(lines)+len(refs) != 0 {
			t.Fatal("partial method exposed without constraints")
		}
	}
}

func TestLearningAdminReadAndDecisions(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	admin := newTeamClient(t, db, boss)
	user := newTeamClient(t, db, member)
	c, err := db.CreateLearningCandidate(ctx, store.LearningCandidateInput{Kind: store.LearningKindKnowledge, Title: "新的知识", Content: "检查资料来源"})
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"id":%d}`, c.ID)
	user.request("POST", "/api/tools/approve_learning_candidate", body, "member", 404)
	admin.request("GET", "/api/admin/learning", "", "", 200)
	after, err := db.LearningCandidateByID(ctx, c.ID)
	if err != nil || !after.UpdatedAt.Equal(c.UpdatedAt) || after.Status != c.Status {
		t.Fatalf("GET mutated proposal %+v %v", after, err)
	}
	if got := admin.tool("approve_learning_candidate", body, "early"); got.Status != "rejected" || got.ErrorType != "not_publishable" {
		t.Fatalf("invalid publication %+v", got)
	}
	input := fmt.Sprintf(`{"id":%d,"memory_class":"durable"}`, c.ID)
	if got := admin.tool("classify_learning_candidate", input, "class"); got.Status != "succeeded" {
		t.Fatalf("classify %+v", got)
	}
	got := admin.tool("approve_learning_candidate", body, "save")
	if got.Status != "succeeded" || got.Data["knowledge_id"] == nil {
		t.Fatalf("publish %+v", got)
	}
	if again := admin.tool("approve_learning_candidate", body, "save"); again.Data["knowledge_id"] != got.Data["knowledge_id"] {
		t.Fatal("repeated publish did not replay")
	}
	if got := admin.tool("reject_learning_candidate", body, "late"); got.Status != "rejected" || got.ErrorType != "conflict" {
		t.Fatalf("stale rejection %+v", got)
	}
}

type practiceSuggestionEngine struct {
	calls []*ai.TurnRequest
	text  string
	err   error
}

func (*practiceSuggestionEngine) Name() string { return "practice-fixture" }

func (e *practiceSuggestionEngine) RunTurn(_ context.Context, req *ai.TurnRequest) (*ai.TurnResult, error) {
	e.calls = append(e.calls, req)
	return &ai.TurnResult{Text: e.text, Usage: ai.Usage{InputTokens: 25, OutputTokens: 12}}, e.err
}

func checkPracticeSuggestion(t *testing.T, db *store.Store, bossID int64, admin, user teamClient, url string) {
	t.Helper()
	admin.t, user.t = t, t
	endpoint := url + "/suggest"
	const input = `{"revision":1,"content":{"version":1,"summary":"核查","trigger":"库存","procedure":"核对数量","constraints":"只用本期"}}`
	user.request("POST", endpoint, input, "", 403)
	admin.request("POST", endpoint, input, "", 503)
	engine := &practiceSuggestionEngine{text: `{"version":1,"trigger":"库存, 盘点","summary":"复核库存","procedure":"核实本期实际结余","constraints":"只用本期"}`}
	s := &Server{store: db, orch: chat.New(db, engine, tools.Deps{Store: db}, time.UTC, false, time.Minute)}
	admin.h = s.Handler()
	admin.request("POST", endpoint, strings.Replace(input, `"revision":1`, `"revision":10`, 1), "", 409)
	admin.request("POST", endpoint, strings.Replace(input, "核对数量", "password=secret1234", 1), "", 400)
	admin.request("POST", endpoint, strings.Replace(input, `"revision"`, `"note":"审核私密信息","revision"`, 1), "", 400)
	if len(engine.calls) != 0 {
		t.Fatal("invalid request reached engine")
	}
	var preview store.SkillContent
	if err := json.Unmarshal([]byte(admin.request("POST", endpoint, input, "", 200)), &preview); err != nil || preview.Trigger != "库存、盘点" || len(engine.calls) != 1 {
		t.Fatalf("unexpected preview: %+v %v", preview, err)
	}
	req := engine.calls[0]
	if req.Mode != ai.TurnModeOneShot || !req.DisableSession || !req.JSONOutput || len(req.Tools) != 0 || req.UserText != `{"version":1,"trigger":"库存","summary":"核查","procedure":"核对数量","constraints":"只用本期"}` {
		t.Fatal("preview must use only the four submitted fields without tools or history")
	}
	var tokens int
	if err := db.Pool().QueryRow(t.Context(), `SELECT sum(input_tokens+output_tokens) FROM ai_usage
		WHERE user_id=$1 AND kind='practice_suggestion' AND worker_attempt_id IS NULL`, bossID).Scan(&tokens); err != nil || tokens != 37 {
		t.Fatalf("wrong preview accounting: %d %v", tokens, err)
	}
	for _, invalid := range []string{`{}`, strings.Replace(engine.text, "核实本期实际结余", "password=secret1234", 1), strings.Replace(engine.text, `"version":1`, `"version":1,"action":"publish"`, 1)} {
		engine.text = invalid
		if reply := admin.request("POST", endpoint, input, "", 422); strings.Contains(reply, "secret1234") {
			t.Fatal("unsafe output leaked")
		}
	}
	engine.err = fmt.Errorf("private provider detail")
	if reply := admin.request("POST", endpoint, input, "", 502); strings.Contains(reply, "private provider detail") {
		t.Fatal("model error leaked")
	}
	var original store.WorkerPractice
	if err := json.Unmarshal([]byte(admin.request("GET", url, "", "", 200)), &original); err != nil || original.Revision != 1 || original.Status != "pending" || original.Current.Content.Procedure != "先核验库存" {
		t.Fatalf("preview changed draft: %+v %v", original, err)
	}
}
