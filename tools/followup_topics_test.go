package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

func TestSimilarFollowupsUsesOnlyDisjointScopedReferences(t *testing.T) {
	u := &store.User{ID: 123, Name: "omit-me"}
	items := []store.FollowupTitle{
		{ID: 27, Version: "1:3", Title: "排查文档导出慢", Scope: 1},
		{ID: 18, Version: "2:3", Title: "文档导出慢", Scope: 1},
		{ID: 11, Title: "排查文档导出慢", Scope: 2},
		{ID: 10, Title: "文档导出慢", Scope: 2},
		{ID: 9, Title: "孤立", Scope: 3},
		{ID: 8, Title: " ", Scope: 3},
	}
	calls := 0
	reply := `{"groups":[[2,1]]}`
	d := Deps{SubcallAI: func(_ context.Context, user *store.User, r SubcallRequest) (string, error) {
		calls++
		if user.Name != "" || user.ID != u.ID || !r.JSONOutput || r.Reasoning != ai.ReasoningDisabled || r.Purpose != "followup_topics" ||
			strings.Contains(r.Prompt, "孤立") || strings.Contains(r.Prompt, "1:3") || strings.Contains(r.Prompt, "omit-me") || strings.Contains(r.Prompt, `"id"`) {
			t.Fatal(user, r)
		}
		return reply, nil
	}}
	run := func(rows []store.FollowupTitle) ([][]store.FollowupRef, bool) {
		return similarFollowups(t.Context(), d, u, rows)
	}
	if groups, ok := run(items[4:]); !ok || len(groups) != 0 || calls != 0 {
		t.Fatal(groups, ok, calls)
	}
	want := []store.FollowupRef{{ID: 27, Version: "1:3"}, {ID: 18, Version: "2:3"}}
	if groups, ok := run(items); !ok || len(groups) != 1 || !slices.Equal(groups[0], want) {
		t.Fatal(groups, ok)
	}
	for _, reply = range []string{`{}`, `{"groups":null}`, `{"groups":[[]]}`, `{"groups":[[2]]}`, `{"groups":[[1,1]]}`, `{"groups":[[0,1]]}`, `{"groups":[[5,1]]}`,
		`{"groups":[[1,3]]}`, `{"groups":[[1,2],[2,1]]}`, `{"groups":[[1,2]],"action":"ignore"}`, `{"groups":[]}{}`, strings.Repeat(" ", 4096) + `{"groups":[]}`} {
		if groups, ok := run(items); ok || groups != nil {
			t.Fatalf("accepted %.45s: %v", reply, groups)
		}
	}
	reply = `{"groups":[]}`
	if groups, ok := run(items); !ok || groups == nil || len(groups) != 0 {
		t.Fatal(groups, ok)
	}
}

func TestInspectFollowupsRechecksVisibilityAndNeverReviews(t *testing.T) {
	db, ctx := openToolsTestStore(t), t.Context()
	owner, peer := mkToolsUser(t, db, "owner-secret", true), mkToolsUser(t, db, "peer-secret", true)
	now := time.Now()
	add := func(chat int64, age int, flag string) int64 {
		t.Helper()
		if err := db.SaveTelegramGroupState(ctx, store.TelegramGroupState{ChatID: chat, Status: "member", Title: "group-secret"}); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveTelegramGroupMonitor(ctx, store.TelegramGroupMonitor{ChatID: chat, Enabled: true, NotifyUserID: owner.ID, CreatedBy: owner.ID}); err != nil {
			t.Fatal(err)
		}
		session, err := db.StartGroupSession(ctx, owner.ID, fmt.Sprintf("telegram:group:%d", chat), "eino")
		if err != nil {
			t.Fatal(err)
		}
		msg, err := db.AppendMessageWithEnvelope(ctx, session.ID, "user", "message-secret", store.MessageEnvelope{Provider: "telegram", ExternalChatRef: fmt.Sprint(chat), ExternalMessageRef: fmt.Sprint(age + 10)})
		if err != nil {
			t.Fatal(err)
		}
		e, err := db.UpsertWorkEvidence(ctx, store.WorkEvidenceInput{
			SourceType: store.WorkEvidenceSourceTelegramGroupAnalysis, SourceKey: fmt.Sprint("source-secret-", age), Kind: store.WorkEvidenceRisk, Status: store.WorkEvidenceObserved,
			Title: fmt.Sprint("文档导出慢进度", age), Content: "content-secret", SourceMessageID: &msg, ActorUserID: &peer.ID,
			Confidence: 0.9, EventAt: now.Add(-time.Duration(age) * time.Hour), Metadata: json.RawMessage(fmt.Sprintf(`{"telegram_chat_id":%d%s}`, chat, flag)), CreatedBy: &owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	const a, b = -1007654322001, -1007654322002
	old := add(a, 3, "")
	newer := add(a, 1, `,"follow_up":true`)
	add(b, 2, "")
	add(a, 0, `,"follow_up":false`)
	calls := 0
	var during func()
	d := Deps{Store: db, SubcallAI: func(_ context.Context, u *store.User, r SubcallRequest) (string, error) {
		calls++
		if u.ID != owner.ID || u.Name != "" || strings.Contains(r.Prompt, "secret") || strings.Contains(r.Prompt, "7654322") || strings.Contains(r.Prompt, "进度2") || strings.Contains(r.Prompt, "进度0") || !strings.Contains(r.Prompt, "进度1") || !strings.Contains(r.Prompt, "进度3") {
			t.Fatal(u, r)
		}
		if during != nil {
			during()
		}
		return `{"groups":[[2,1]]}`, nil
	}}
	run := func(u *store.User, raw string, ok bool) ToolResultEnvelope {
		t.Helper()
		out, err := inspectFollowups(WithResultData(ctx), d, u, []byte(raw))
		env, parsed := ParseToolResult(out)
		if err != nil || !parsed || ok == ToolResultRejected(out) || strings.Contains(out, "secret") || !ok && strings.Contains(out, "进度") {
			t.Fatal(out, err)
		}
		return env
	}
	all := run(owner, `{}`, true)
	if !strings.Contains(all.Message, "进度2") || !strings.Contains(all.Message, "线索") || strings.Contains(all.Message, "进度0") {
		t.Fatal(all)
	}
	if page := run(owner, `{"offset":2}`, true); !strings.Contains(page.Message, "进度3") || strings.Contains(page.Message, "进度1") {
		t.Fatal(page)
	}
	args := fmt.Sprintf(`{"ids":[%d,%d],"group_similar":true}`, old, newer)
	run(peer, args, false)
	run(owner, fmt.Sprintf(`{"ids":[%d,%d],"group_similar":true}`, old, old), false)
	run(owner, `{"ids":[],"group_similar":true}`, false)
	run(owner, `{"ids":[1],"offset":1}`, false)
	if calls != 0 {
		t.Fatal(calls)
	}
	advice := run(owner, args, true)
	var data struct {
		Groups [][]store.FollowupRef
		Count  int
	}
	if err := json.Unmarshal(advice.Data, &data); err != nil || calls != 1 || data.Count != 2 || len(data.Groups) != 1 || len(data.Groups[0]) != 2 || data.Groups[0][0].ID != newer || data.Groups[0][1].ID != old || data.Groups[0][0].Version == "" {
		t.Fatal(advice, err)
	}
	if page, err := db.TelegramFollowups(ctx, owner.ID, false, 0, 0); err != nil || page.Pending != 3 || page.Hints != 2 || page.Handled != 0 {
		t.Fatal(page, err)
	}
	during = func() {
		if err := db.SaveTelegramGroupMonitor(ctx, store.TelegramGroupMonitor{ChatID: a, Enabled: false, NotifyUserID: owner.ID, CreatedBy: owner.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if rejected := run(owner, args, false); rejected.ErrorType != "followup_changed" {
		t.Fatal(rejected)
	}
	run(owner, args, false)
	if calls != 2 {
		t.Fatal(calls)
	}
}
