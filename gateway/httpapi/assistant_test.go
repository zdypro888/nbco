package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestAssistantHistoryAndNewTopic(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	owner, other := newTeamClient(t, db, member), newTeamClient(t, db, boss)
	const list = "/api/assistant/history"
	const next = "/api/assistant/new-topic"
	history := func(c teamClient, query string) store.ConversationHistory {
		t.Helper()
		raw := c.request("GET", list+query, "", "", 200)
		var page store.ConversationHistory
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, "private") || strings.Contains(raw, strings.Repeat("a", 48)) {
			t.Fatal("private or non-visible content was returned")
		}
		return page
	}
	if page := history(owner, ""); page.Through != 0 || page.Items == nil || len(page.Items) != 0 {
		t.Fatal(page)
	}
	owner.request("GET", list+"?before=-1", "", "", 400)
	start := func(channel string) int64 {
		t.Helper()
		session, err := db.StartSession(ctx, member.ID, channel, "test")
		if err != nil {
			t.Fatal(err)
		}
		return session.ID
	}
	begin := func(sessionID int64, channel, key, question string) int64 {
		t.Helper()
		turn, created, err := db.BeginConversationTurn(ctx, key, member.ID, sessionID, channel, question)
		if err != nil || !created {
			t.Fatalf("begin %t %v", created, err)
		}
		return turn.ID
	}
	complete := func(id int64, answer string) {
		t.Helper()
		_, err := db.CompleteConversationTurn(ctx, store.ConversationTurnCompletion{
			TurnID: id, AssistantText: answer, ResultText: "private result", EngineSession: "private session",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	complete(begin(start(Channel), Channel, "api", "private unrelated question"), "private unrelated answer")
	sid := start(ihtmlChatChannel)
	var last int64
	for i := range 18 {
		key := fmt.Sprintf("turn-%d", i)
		last = begin(sid, ihtmlChatChannel, key, key)
		complete(last, "已完成 "+strings.Repeat("a", 48))
	}
	if got := history(other, "?user_id=2"); got.SessionID != 0 || len(got.Items) != 0 {
		t.Fatal("admin saw another account's conversation")
	}
	page := history(owner, "")
	if page.SessionID != sid || page.Through != last || page.Next == 0 || len(page.Items) != 16 ||
		page.Items[0].Question != "turn-17" || !strings.Contains(page.Items[0].Answer, "redacted") {
		t.Fatalf("first page %d %d %d", page.SessionID, page.Through, len(page.Items))
	}
	if tail := history(owner, fmt.Sprintf("?before=%d", page.Next)); len(tail.Items) != 2 || tail.Items[0].Question != "turn-1" || tail.Next != 0 {
		t.Fatal("wrong cursor")
	}
	req := func(through int64) string { return fmt.Sprintf(`{"session_id":%d,"through":%d}`, sid, through) }
	owner.request("POST", next, req(last), "", 428)
	other.request("POST", next, req(last), "other", 409)
	open := begin(sid, ihtmlChatChannel, "pending", "private prompt")
	owner.request("POST", next, req(open), "running", 409)
	if _, err := db.Pool().Exec(ctx, `UPDATE conversation_turns SET status='awaiting_approval' WHERE id=$1`, open); err != nil {
		t.Fatal(err)
	}
	owner.request("POST", next, req(open), "approval", 409)
	if _, err := db.Pool().Exec(ctx, `UPDATE conversation_turns SET status='failed' WHERE id=$1`, open); err != nil {
		t.Fatal(err)
	}
	owner.request("POST", next, req(last), "stale", 409)
	raw := owner.request("POST", next, req(open), "switch", 200)
	if retry := owner.request("POST", next, req(open), "switch", 200); strings.TrimSpace(raw) != strings.TrimSpace(retry) {
		t.Fatal("lost response created another topic")
	}
	owner.request("POST", next, req(open), "switch-again", 409)
	after := history(owner, "")
	if after.SessionID == sid || after.SessionID <= 0 || after.Through != 0 || after.Items[0].SessionID != sid {
		t.Fatal("history missing or old context still active")
	}
	if _, _, err := db.BeginConversationTurn(ctx, "late", member.ID, sid, ihtmlChatChannel, "stale write"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("late write %v", err)
	}
	if _, created, err := db.BeginConversationTurn(ctx, "turn-17", member.ID, sid, ihtmlChatChannel, "turn-17"); err != nil || created {
		t.Fatalf("old receipt %v", err)
	}
	complete(begin(after.SessionID, ihtmlChatChannel, "next", "新话题"), strings.Repeat("长", 9000))
	got := history(owner, "").Items[0]
	if got.SessionID != after.SessionID || len([]rune(got.Answer)) != 8193 || !strings.HasSuffix(got.Answer, "…") {
		t.Fatal("long results must stay bounded")
	}
}
