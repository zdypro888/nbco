package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
)

func TestFollowupSummaryUsesFrozenFactsWithoutNotifying(t *testing.T) {
	s, _ := openTelegramAuditStore(t)
	ctx := t.Context()
	u, err := s.CreateUser(ctx, "负责人", true, store.Identity{Provider: "test", ExternalID: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	chat := int64(-1001234567890)
	session, err := s.StartGroupSession(ctx, u.ID, groupChannel(chat), "eino")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.AppendMessageWithEnvelope(ctx, session.ID, "user", "原文不应出现在摘要里", store.MessageEnvelope{Provider: Provider, ExternalChatRef: fmt.Sprint(chat), ExternalMessageRef: "6"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTelegramGroupState(ctx, store.TelegramGroupState{ChatID: chat, Title: "甲&乙", Status: "member"}); err != nil {
		t.Fatal(err)
	}
	through := time.Now().UTC()
	raw := fmt.Sprintf(`{"notify":false,"facts":[
	{"kind":"update","title":"确认 <X>","content":"周五前确认","source_message_ids":[%[1]d],"follow_up":true},
	{"kind":"decision","content":"复查预算","source_message_ids":[%[1]d],"follow_up":true},
	{"kind":"deliverable","content":"已经交了","source_message_ids":[%[1]d],"follow_up":true},
	{"kind":"risk","content":"风险已经解除","source_message_ids":[%[1]d],"follow_up":false},
	{"kind":"risk","content":"旧风险","source_message_ids":[%[1]d]},
	{"kind":"update","content":"普通通知","source_message_ids":[%[1]d]},
	{"kind":"update","content":"未知来源","source_message_ids":[-1],"follow_up":true}
	]}`, id)
	mon := store.TelegramGroupMonitor{ChatID: chat, Enabled: true, NotifyUserID: u.ID, CreatedAt: through.Add(-time.Hour),
		AnalysisOwner: "test", AnalysisThrough: through, BatchThrough: through, BatchLastMessageID: id, BatchResult: json.RawMessage(raw)}
	stopped, cancel := context.WithCancel(ctx)
	cancel() // Replay only the frozen batch, without scheduling the next page.
	g := &Gateway{store: s, monitorInstanceID: "test", publicBaseURL: "https://example.org/work/", runCtx: stopped}
	for range 2 {
		if err := s.SaveTelegramGroupMonitor(ctx, mon); err != nil {
			t.Fatal(err)
		}
		g.evaluateGroupMonitor(ctx, mon, []store.ChatMessage{{ID: id, CreatedAt: through}}, through)
	}
	day, err := s.Today(ctx, u.ID, 10, 0, false)
	if err != nil || day.Total != 2 || day.Followups != 2 || day.FollowupHints != 1 {
		t.Fatal(day, err)
	}
	view := toTelegramHTML(g.todaySummary(ctx, u.ID))
	if strings.Contains(view, "旧风险") || !strings.Contains(view, "1 条群聊线索") || !strings.Contains(view, "followups=1") {
		t.Fatal(view)
	}
	got := toTelegramHTML(g.followupSummary(ctx, u.ID))
	for _, want := range []string{"待处理 3 项", "甲&amp;乙", "确认 &lt;X&gt;", "复查预算", "旧风险", `https://t.me/c/1234567890/6`, `https://example.org/work/?view=tasks&amp;followups=1`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, bad := range []string{"已经交了", "风险已经解除", "普通通知", "未知来源", "原文不应", "<X>"} {
		if strings.Contains(got, bad) {
			t.Fatalf("leaked %q in %s", bad, got)
		}
	}
}

func TestFollowupCommandAndWorkspaceLink(t *testing.T) {
	if !isTelegramPrivateDirectCommand("/followups") || isTelegramGroupDirectCommand("/followups") {
		t.Fatal("not private")
	}
	for _, url := range []string{"", "http://example.org", "https://a:b@example.org", "https://example.org/?q=a", "/relative"} {
		g := &Gateway{publicBaseURL: url}
		if got := g.followupLink(); strings.Contains(got, "href") || !strings.Contains(got, "工作中心") {
			t.Fatalf("unexpected link %q", got)
		}
	}
}
