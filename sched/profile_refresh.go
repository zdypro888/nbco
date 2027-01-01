package sched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// Only the IDs of confirmed changes go into a successful internal batch
// result. Never forward a model's report or profile contents to the channel.
type profileChanges struct {
	Updated []int64 `json:"updated_user_ids"`
}

func profileWriteResult(authorID int64, execution chat.AutomationExecution) (string, string, string) {
	var changes profileChanges
	confirmed := 0
	for _, step := range execution.Evidence {
		if step.Tool != "save_infos_on_user" || step.Effect != ai.ToolEffectWrite || step.Error != "" || step.Replayed || step.ApprovalRejected {
			continue
		}
		result, ok := tools.ParseToolResult(step.Result)
		var receipt struct {
			UserID    int64  `json:"user_id"`
			AuthorID  int64  `json:"author_id"`
			Operation string `json:"operation"`
			Saved     *int   `json:"saved_count"`
			Changed   *bool  `json:"changed"`
		}
		if !ok || result.Status != "succeeded" || json.Unmarshal(result.Data, &receipt) != nil ||
			receipt.Operation != "replace" || receipt.AuthorID != authorID || receipt.UserID <= 0 ||
			receipt.Saved == nil || *receipt.Saved < 0 || receipt.Changed == nil {
			continue
		}
		confirmed++
		if *receipt.Changed && !slices.Contains(changes.Updated, receipt.UserID) {
			changes.Updated = append(changes.Updated, receipt.UserID)
		}
	}
	if confirmed == 0 || confirmed != execution.SuccessfulActionCalls {
		return "画像写入范围待核对。", store.AutomationOutcomeUncertain, "部分成功调用缺少完整的画像保存回执"
	}
	if len(changes.Updated) == 0 {
		return "画像内容未变化。", store.AutomationOutcomeNoChange, ""
	}
	raw, _ := json.Marshal(changes)
	return string(raw), store.AutomationOutcomeSucceeded, ""
}

func (s *Scheduler) deliverProfileRefreshSummary(ctx context.Context, snapshot *store.AutomationSnapshot, batches []string, runs map[string]*store.AutomationRun, expires time.Time) {
	adminID, month := snapshot.SubjectID, snapshot.OccurrenceKey
	run, err := s.store.ClaimAutomationRunUntil(ctx, kvProfileRefresh, month+":summary", adminID, time.Now().UTC(), expires)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Warn("认领画像盘点汇总失败", "user", adminID, "err", err)
		}
		return
	}
	// Reuse the exact prepared text after an interrupted send. In particular,
	// never generate a different body for an existing delivery key.
	if run.ResultText == "" {
		keys := make([]string, len(batches))
		for i, batch := range batches {
			keys[i] = "scheduler:" + automationExecutionKey(runs[batch])
		}
		// Older schedulers sent each batch individually. A mixed deployment
		// may have already attempted only some of this month's notifications.
		started, err := s.store.StartedNotificationKeys(ctx, adminID, keys)
		if err != nil {
			s.retryAutomation(ctx, run, "读取画像盘点投递记录失败: "+err.Error())
			return
		}
		var summary profileSummary
		for i, batch := range batches {
			if started[keys[i]] {
				continue
			}
			start := i * profileRefreshBatchSize
			scope := snapshot.ItemIDs[start:min(start+profileRefreshBatchSize, len(snapshot.ItemIDs))]
			summary.add(runs[batch], scope)
		}
		text, outcome := summary.report(month)
		if err := s.prepareAutomationResult(ctx, run, text, outcome, ""); err != nil {
			s.retryAutomation(ctx, run, err.Error())
			return
		}
		slog.Info("月度人员盘点汇总已记录", "month", month, "batches", len(batches), "previously_attempted", len(started),
			"updated_users", summary.updated, "unconfirmed_scope", len(summary.unconfirmed),
			"incomplete_scope", len(summary.incomplete), "notify", outcome != store.AutomationOutcomeNoChange)
	}
	if run.Outcome == store.AutomationOutcomeNoChange {
		s.completeAutomation(ctx, run)
		return
	}
	s.sendPool.submit(ctx, func() {
		s.deliverPreparedAutomation(ctx, run, adminID, run.ResultText, "月度人员盘点汇总")
	})
}

type profileSummary struct {
	updated     int
	unconfirmed []int64
	incomplete  []int64
}

func (s *profileSummary) add(run *store.AutomationRun, scope []int64) {
	switch run.Outcome {
	case store.AutomationOutcomeNoChange:
		return
	case store.AutomationOutcomeSucceeded:
		var changes profileChanges
		if json.Unmarshal([]byte(run.ResultText), &changes) == nil && len(changes.Updated) > 0 {
			slices.Sort(changes.Updated)
			ids := slices.Compact(changes.Updated)
			if !slices.ContainsFunc(ids, func(id int64) bool { return !slices.Contains(scope, id) }) {
				s.updated += len(ids)
				return
			}
		}
		// A pre-upgrade, unsent batch can have prose instead of committed IDs.
		// Do not infer a head count from its wording or size.
		fallthrough
	case store.AutomationOutcomeUncertain:
		s.unconfirmed = append(s.unconfirmed, scope...)
	default:
		s.incomplete = append(s.incomplete, scope...)
	}
}

func (s profileSummary) report(month string) (string, string) {
	var lines []string
	if s.updated > 0 {
		lines = append(lines, fmt.Sprintf("已更新 %d 人的工作画像。", s.updated))
	}
	if len(s.unconfirmed) > 0 {
		lines = append(lines, "部分写入结果未确认，请核对以下范围内的成员画像。\n"+profileScope(s.unconfirmed))
	}
	if len(s.incomplete) > 0 {
		lines = append(lines, "以下范围的盘点未完成。\n"+profileScope(s.incomplete))
	}
	if len(lines) == 0 {
		return "本月没有需要新通知的画像变更或异常。", store.AutomationOutcomeNoChange
	}
	return "🧭 月度人员盘点 · " + month + "\n" + strings.Join(lines, "\n"), store.AutomationOutcomeSucceeded
}

func profileScope(ids []int64) string {
	const limit = 12
	var refs []string
	for _, id := range ids[:min(len(ids), limit)] {
		refs = append(refs, fmt.Sprintf("#%d", id))
	}
	text := "成员编号 " + strings.Join(refs, "、")
	if len(ids) > limit {
		text += fmt.Sprintf(" 等 %d 人", len(ids))
	}
	return text
}
