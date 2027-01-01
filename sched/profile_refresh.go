package sched

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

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

func profileRefreshReport(_ context.Context, month string, batches []maintenanceBatch) (maintenanceReport, error) {
	report := maintenanceReport{body: "🧭 月度人员盘点 · " + month}
	for _, batch := range batches {
		if batch.run.Status != "done" || batch.run.Outcome != store.AutomationOutcomeSucceeded {
			continue
		}
		var changes profileChanges
		if json.Unmarshal([]byte(batch.run.ResultText), &changes) == nil && len(changes.Updated) > 0 {
			slices.Sort(changes.Updated)
			ids := slices.Compact(changes.Updated)
			if !slices.ContainsFunc(ids, func(id int64) bool { return !slices.Contains(batch.ids, id) }) {
				report.changed += len(ids)
				continue
			}
		}
		// A pre-upgrade, unsent batch can have prose instead of committed IDs.
		// Do not infer a head count from its wording or size.
		report.unconfirmed = append(report.unconfirmed, batch.ids...)
	}
	if report.changed > 0 {
		report.body += fmt.Sprintf("\n已更新 %d 人的工作画像。", report.changed)
	}
	return report, nil
}
