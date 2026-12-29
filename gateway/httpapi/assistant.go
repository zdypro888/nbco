package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	ihtml "github.com/zdypro888/ihtml"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

func (s *Server) handleAssistantHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var before int64
	q := r.URL.Query()
	if q.Has("before") {
		var err error
		before, err = parseID(q.Get("before"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的对话分页参数"})
			return
		}
	}
	page, err := s.store.ConversationHistoryPage(r.Context(), u.ID, ihtmlChatChannel, before)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法读取对话记录"})
		return
	}
	for i := range page.Items {
		item := &page.Items[i]
		item.Question = textfmt.TruncateRunes(textfmt.RedactSecrets(item.Question), 4096)
		item.Answer = textfmt.TruncateRunes(textfmt.RedactSecrets(item.Answer), 8192)
	}
	writeJSON(w, http.StatusOK, struct {
		*store.ConversationHistory
		Preview *ihtmlApprovalPreview `json:"pending,omitempty"`
	}{page, ihtmlHistoryPreview(page.Pending)})
}

func (s *Server) handleNewTopic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var req struct {
		SessionID int64 `json:"session_id"`
		Through   int64 `json:"through"`
	}
	if err := decodeJSON(w, r, &req); err != nil || req.SessionID <= 0 || req.Through <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少当前话题或最新轮次"})
		return
	}
	key, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	payload, _ := json.Marshal(req)
	receipt, created, err := s.beginHTTPAction(r.Context(), u.ID, "new-topic", payload, key)
	if err != nil || !created {
		writeHTTPActionClaimError(w, err, receipt)
		return
	}
	id, err := s.store.StartNextTopic(r.Context(), u.ID, ihtmlChatChannel, req.SessionID, req.Through)
	if err != nil {
		s.failHTTPAction(r.Context(), receipt.Key, err)
		switch {
		case errors.Is(err, store.ErrTurnInProgress):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "当前有正在进行或等待确认的操作，请先处理。"})
		case errors.Is(err, store.ErrConflict):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "话题已更新，请刷新后再试。"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能确认切换结果，请刷新查看。"})
		}
		return
	}
	result := map[string]int64{"session_id": id}
	if err := s.completeHTTPActionWithResult(r.Context(), receipt.Key, result); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "新话题已开启，请刷新查看。"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// Historical cards have no execution authority. The SDK can request a fresh
// review by ID. Only the live, signed card can carry an actual user decision.
type ihtmlApprovalPreview struct {
	MessageID  string                  `json:"message_id"`
	Question   string                  `json:"question"`
	Operations []ihtmlOperationPreview `json:"operations"`
}

type ihtmlOperationPreview struct {
	ID               string                 `json:"id"`
	AfterMessageID   string                 `json:"afterMessageId"`
	ProposalRecorded bool                   `json:"proposalRecorded"`
	Status           string                 `json:"status"`
	Call             ihtml.ProposedToolCall `json:"call"`
}

func ihtmlHistoryPreview(p *store.PendingTurnPreview) *ihtmlApprovalPreview {
	if p == nil {
		return nil
	}
	preview := &ihtmlApprovalPreview{
		MessageID: fmt.Sprintf("pending-%d", p.TurnID),
		Question:  textfmt.TruncateRunes(textfmt.RedactSecrets(p.Question), 2048),
	}
	for _, tool := range p.Tools {
		if _, decided := p.Decisions[tool.InterruptID]; decided {
			continue
		}
		id := ihtmlApprovalID(p.ID, tool.InterruptID)
		if len(id) > 256 {
			continue
		}
		reason, view := ihtmlApprovalDetails(tool.ToolName, tool.Args)
		preview.Operations = append(preview.Operations, ihtmlOperationPreview{
			ID: id, AfterMessageID: preview.MessageID, ProposalRecorded: true, Status: ihtml.ChatToolPending,
			Call: ihtml.ProposedToolCall{
				Name: tool.ToolName, Title: ihtmlToolTitle(tool.ToolName), Reason: reason, Presentation: view,
				Risk: ihtml.ChatRiskHigh, ConfirmationExpires: p.ExpiresAt.Unix(),
			},
		})
	}
	if len(preview.Operations) == 0 {
		return nil
	}
	return preview
}
