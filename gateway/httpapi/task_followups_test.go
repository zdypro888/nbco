package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func seedFollowups(t *testing.T, db *store.Store, u *store.User) []int64 {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	chatID := int64(-1001234500345)
	if _, err := db.Pool().Exec(ctx, "TRUNCATE kv_state"); err != nil {
		t.Fatal(err)
	}
	must(db.SaveTelegramGroupState(ctx, store.TelegramGroupState{ChatID: chatID, Status: "member", Title: "项目协作组"}))
	must(db.SaveTelegramGroupMonitor(ctx, store.TelegramGroupMonitor{ChatID: chatID, Enabled: true, NotifyUserID: u.ID, CreatedBy: u.ID}))
	session, err := db.StartGroupSession(ctx, u.ID, fmt.Sprintf("telegram:group:%d", chatID), "eino")
	must(err)
	var ids []int64
	for i, example := range []struct{ kind, title, content string }{
		{"decision", "核对周报数据", "周五下班前核对各组填报的数据，再发最终版。"},
		{"risk", "演示环境仍未恢复", "演示环境还无法访问，可能影响明天的内部评审。"},
		{"update", "整理评审意见", "小李答应明早汇总大家的修改意见。"},
	} {
		id, err := db.AppendMessageWithEnvelope(ctx, session.ID, "user", "群聊原文", store.MessageEnvelope{Provider: "telegram", ExternalChatRef: fmt.Sprint(chatID), ExternalMessageRef: fmt.Sprint(i + 90)})
		must(err)
		e, err := db.UpsertWorkEvidence(ctx, store.WorkEvidenceInput{SourceType: store.WorkEvidenceSourceTelegramGroupAnalysis,
			SourceKey: fmt.Sprintf("group-%d", id), Kind: example.kind, Status: store.WorkEvidenceObserved, Title: example.title, Content: example.content,
			SourceMessageID: &id, Confidence: 0.85, CreatedBy: &u.ID, EventAt: time.Now().Add(-time.Duration(i+1) * time.Hour),
			Metadata: json.RawMessage(fmt.Sprintf(`{"telegram_chat_id":%d,"follow_up":true,"source_message_ids":[%d]}`, chatID, id))})
		must(err)
		ids = append(ids, e.ID)
	}
	return ids
}

func TestFollowupAuthenticationResponseIsNotCached(t *testing.T) {
	h := (&Server{}).Handler()
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/task-followups?limit=0"},
		{"POST", "/api/task-followups/1"},
		{"POST", "/api/task-followups/batch"},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if got := w.Result().Header.Get("Cache-Control"); w.Code != 401 || got != "no-store" {
			t.Errorf("%s %s: status %d Cache-Control %q", tc.method, tc.path, w.Code, got)
		}
	}
}

func TestWebTelegramFollowups(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	owner, other := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	ids := seedFollowups(t, db, boss)
	const path = "/api/task-followups"
	list := func(c teamClient, query string) store.TelegramFollowupPage {
		t.Helper()
		body := c.request("GET", path+query, "", "", 200)
		var p store.TelegramFollowupPage
		if err := json.Unmarshal([]byte(body), &p); err != nil || strings.Contains(body, "群聊原文") || strings.Contains(body, "telegram_chat_id") {
			t.Fatalf("invalid page %s %v", body, err)
		}
		return p
	}
	for _, bad := range []string{"?limit=-1", "?limit=51", "?offset=bad", "?view=all"} {
		owner.request("GET", path+bad, "", "", 400)
	}
	if p := list(owner, "?limit=0"); p.Pending != 3 || len(p.Items) != 0 {
		t.Fatalf("counts %+v", p)
	}
	if p := list(other, ""); p.Enabled || p.Pending != 0 || len(p.Items) != 0 {
		t.Fatalf("private %+v", p)
	}
	first := fmt.Sprintf("%s/%d", path, ids[0])
	other.request("POST", first, `{"action":"ignore"}`, "", 409)
	for _, bad := range []string{`{}`, `{"action":"link"}`, `{"action":"restore"}`, `{"action":"ignore","task_id":1}`} {
		owner.request("POST", first, bad, "", 400)
	}
	owner.request("POST", first, `{"action":"ignore"}`, "", 200)
	p := list(owner, "?view=handled")
	if p.Pending != 2 || p.Handled != 1 || len(p.Items) != 1 || p.Items[0].ReviewID == nil {
		t.Fatalf("ignored %+v", p)
	}
	owner.request("POST", first, fmt.Sprintf(`{"action":"restore","review_id":%d}`, *p.Items[0].ReviewID), "", 200)
	owner.request("POST", first, `{"action":"handled"}`, "", 200)
	p = list(owner, "?view=handled")
	if len(p.Items) != 1 || p.Items[0].Outcome != "handled" || p.Items[0].TaskID != nil || p.Items[0].ReviewedAt == nil {
		t.Fatalf("acknowledged %+v", p)
	}
	owner.request("POST", first, fmt.Sprintf(`{"action":"restore","review_id":%d}`, *p.Items[0].ReviewID), "", 200)
	project, err := db.CreateProject(t.Context(), "每周协作", "", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	assign := func(id int64) string {
		return fmt.Sprintf(`{"project_id":%d,"assignee_id":%d,"title":"核对周报","description":"周五交付","followup_id":%d}`, project.ID, member.ID, id)
	}
	owner.request("POST", "/api/tools/assign_task", assign(0), "zero", 400)
	// The model-facing schema must not accept web-only confirmation fields.
	for _, tool := range tools.ForUserContext(t.Context(), tools.Deps{Store: db}, boss, nil) {
		if tool.Name == "assign_task" {
			result, err := tool.Handler(t.Context(), json.RawMessage(assign(ids[0])))
			if err != nil || !strings.Contains(result, "rejected") {
				t.Fatalf("model confirmed %s %v", result, err)
			}
		}
	}
	firstResult := owner.tool("assign_task", assign(ids[0]), "confirm")
	if firstResult.Status != "succeeded" || firstResult.Data["created"] != true {
		t.Fatal(firstResult)
	}
	if replay := owner.tool("assign_task", assign(ids[0]), "confirm"); replay.Data["task_id"] != firstResult.Data["task_id"] {
		t.Fatal(replay)
	}
	owner.request("POST", "/api/tools/assign_task", assign(ids[1]), "confirm", 409)
	if again := owner.tool("assign_task", assign(ids[0]), "duplicate"); again.ErrorType != "followup_unavailable" {
		t.Fatal(again)
	}
	second := fmt.Sprintf("%s/%d", path, ids[1])
	owner.request("POST", second, fmt.Sprintf(`{"action":"link","task_id":%.0f}`, firstResult.Data["task_id"]), "", 200)
	p = list(owner, "?view=handled")
	if p.Pending != 1 || p.Handled != 2 || len(p.Items) != 2 || p.Items[0].TaskTitle != "核对周报" || p.Items[1].TaskStatus != "pending" {
		t.Fatalf("after confirmation %+v", p)
	}
	if p := list(other, "?view=handled"); p.Handled != 0 || len(p.Items) != 0 {
		t.Fatalf("assignee saw private review %+v", p)
	}
	if body := other.request("GET", "/api/task-board", "", "", 200); !strings.Contains(body, "核对周报") || strings.Contains(body, "演示环境") || strings.Contains(body, "项目协作组") {
		t.Fatalf("unexpected board %s", body)
	}
}

func TestWebFollowupBatchIsVersionedAndAllOrNothing(t *testing.T) {
	db, boss, user := openAdminAPIFixture(t)
	owner, other := newTeamClient(t, db, boss), newTeamClient(t, db, user)
	ids := seedFollowups(t, db, boss)
	const path = "/api/task-followups"
	page := func(handled bool) store.TelegramFollowupPage {
		var p store.TelegramFollowupPage
		url := path
		if handled {
			url += "?view=handled"
		}
		if err := json.Unmarshal([]byte(owner.request("GET", url, "", "", 200)), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b := store.FollowupBatch{TelegramFollowupReview: store.TelegramFollowupReview{Action: "ignore"}}
	for _, e := range page(false).Items {
		b.Items = append(b.Items, store.FollowupRef{ID: e.ID, Version: e.Version})
	}
	body := func() string {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	all := body()
	if len(b.Items) != 3 {
		t.Fatal(b)
	}
	other.request("POST", path+"/batch", all, "", 409)
	b.Items = append(b.Items, b.Items[0])
	owner.request("POST", path+"/batch", body(), "", 400)
	b.Items = b.Items[:3]
	b.Action = "restore"
	b.ReviewID = 1
	owner.request("POST", path+"/batch", body(), "", 400)
	b.Action = "handled"
	b.ReviewID = 0
	if _, err := db.Pool().Exec(t.Context(), "UPDATE work_evidence SET title='new title',updated_at=clock_timestamp() WHERE id=$1", ids[1]); err != nil {
		t.Fatal(err)
	}
	owner.request("POST", path+"/batch", all, "", 409)
	if p := page(false); p.Pending != 3 || p.Handled != 0 {
		t.Fatal(p)
	}
	b.Items[1].Version = page(false).Items[1].Version
	owner.request("POST", fmt.Sprintf("%s/%d", path, ids[0]), `{"action":"ignore"}`, "", 200)
	owner.request("POST", path+"/batch", body(), "", 409)
	if p := page(false); p.Pending != 2 || p.Handled != 1 {
		t.Fatal(p)
	}
	b.Items = b.Items[1:]
	owner.request("POST", path+"/batch", body(), "", 200)
	owner.request("POST", path+"/batch", body(), "", 409)
	p := page(true)
	if p.Pending != 0 || p.Handled != 3 || p.Items[0].Outcome != "handled" || p.Items[1].Outcome != "handled" {
		t.Fatal(p)
	}
	first := p.Items[0]
	owner.request("POST", fmt.Sprintf("%s/%d", path, first.ID), fmt.Sprintf(`{"action":"restore","review_id":%d}`, *first.ReviewID), "", 200)
	if p := page(false); p.Pending != 1 || p.Handled != 2 || p.Items[0].ID != first.ID {
		t.Fatal(p)
	}
}
