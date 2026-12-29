package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	ihtml "github.com/zdypro888/ihtml"

	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// The browser opens the interactive socket only when it has something to send.
// Loading the read-only preview first must neither decide nor replay the work.
func TestIHTMLLazyApprovalReview(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	owner, other := newTeamClient(t, db, member), newTeamClient(t, db, boss)
	session, err := db.StartSession(ctx, member.ID, ihtmlChatChannel, "eino")
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := db.BeginConversationTurn(ctx, "review-preview", member.ID, session.ID, ihtmlChatChannel, "核对待确认操作")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := db.PauseConversationTurn(ctx, turn.ID, turn.Attempts, "private-checkpoint", "private-engine",
		[]store.ConversationApprovalTool{
			{InterruptID: "action1", ToolName: "ui_delete_page", ToolCallID: "private-call", Args: json.RawMessage(`{"name":"示例页面","note":"private-argument"}`), ArgsHash: "private-hash"},
			{InterruptID: "action2", ToolName: "ui_delete_data", Args: json.RawMessage(`{"key":"record"}`), ArgsHash: "private-hash"},
		}, json.RawMessage(`{"note":"private-progress"}`))
	if err != nil {
		t.Fatal(err)
	}
	const url = "/api/assistant/history"
	load := func(c teamClient, query string) *ihtmlApprovalPreview {
		t.Helper()
		raw := c.request("GET", url+query, "", "", 200)
		for _, forbidden := range []string{"confirmation_nonce", "confirmation_token", "private-", "consent_key", "args_hash", "checkpoint", "\"body\":"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("unexpected %s in display-only response", forbidden)
			}
		}
		var result struct {
			Pending *ihtmlApprovalPreview `json:"pending"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		return result.Pending
	}
	if load(other, "") != nil || load(owner, "?before=1") != nil {
		t.Fatal("preview escaped its account or initial page")
	}
	preview := load(owner, "")
	if preview == nil || preview.Question != "核对待确认操作" || len(preview.Operations) != 2 {
		t.Fatal("missing preview")
	}
	op := preview.Operations[0]
	if op.AfterMessageID != preview.MessageID || op.Status != ihtml.ChatToolPending || !op.ProposalRecorded || op.Call.Title != "删除页面" || op.Call.Presentation == nil || op.Call.Presentation.Facts[0].Value != "示例页面" {
		t.Fatal("incomplete operation preview")
	}
	// No engine is installed: a review reference cannot execute business text.
	var stream []ihtml.ChatStreamEvent
	s := ihtmlSharedSession{ctx: ctx, user: member, hasPreview: true, backend: &ihtmlChatBackend{orch: chat.New(db, nil, tools.Deps{Store: db}, time.UTC, false, time.Minute)}, emitRaw: func(ev ihtml.ChatStreamEvent) error { stream = append(stream, ev); return nil }}
	review := func(ids ...string) *ihtml.ProposedToolCall {
		t.Helper()
		stream = nil
		s.runTurn(&ihtml.ChatClientEvent{Type: ihtml.ChatClientUserMessage, ClientContext: ihtml.ChatClientContext{OperationIDs: ids}, Messages: []ihtml.ChatMessage{{Role: "user", Content: "核对"}}})
		var card *ihtml.ProposedToolCall
		for _, event := range stream {
			switch event.Type {
			case ihtml.ChatStreamTurnError, ihtml.ChatStreamTurnPaused:
				t.Fatalf("unexpected review terminal %s", event.Type)
			case ihtml.ChatStreamConfirmationRequired:
				if card != nil {
					t.Fatal("unrequested card")
				}
				card = event.ToolCall
			}
		}
		if len(stream) == 0 || stream[len(stream)-1].Type != ihtml.ChatStreamAssistantDone {
			t.Fatal("read-only review left a second pending turn")
		}
		return card
	}
	card := review(op.ID)
	if card == nil || card.ID != op.ID || verifyIHTMLApprovalCard([]store.ConversationApproval{*pending}, member.ID, card) != nil {
		t.Fatal("review did not restore the exact signed operation")
	}
	if review("missing") != nil || review(op.ID, "missing") != nil || review(op.ID, op.ID) != nil {
		t.Fatal("invalid review returned an operable card")
	}
	remaining, err := db.PendingConversationApprovals(ctx, member.ID, ihtmlChatChannel)
	if err != nil || len(remaining) != 1 || len(remaining[0].Decisions) != 0 {
		t.Fatal("review changed the decision")
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE conversation_approvals SET expires_at=NOW()-interval '1 minute' WHERE id=$1`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if load(owner, "") != nil || review(op.ID) != nil {
		t.Fatal("expired operation remained actionable")
	}
}
