package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zdypro888/nbco/store"
)

func contributeTask(ctx context.Context, d Deps, u *store.User, id int64, expected *int64, status, note string, fileIDs ...int64) (string, error) {
	var revision int64
	if expected != nil {
		if *expected <= 0 {
			return rejectedToolResult("invalid_arguments", "任务版本无效，请刷新后重试。"), nil
		}
		revision = *expected
	}
	if status == "" && strings.TrimSpace(note) == "" {
		return rejectedToolResult("invalid_arguments", "请填写进度内容。"), nil
	}
	task, chain, err := d.Store.ContributeTask(ctx, id, u.ID, revision, status, note, fileIDs...)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrForbidden):
			return rejectedToolResult("forbidden", "只有当前责任人或协作者能更新执行进度。"), nil
		case errors.Is(err, store.ErrTaskBlocked):
			return rejectedToolResult("blocked", "前置任务尚未验收，暂时只能记录进度。"), nil
		case errors.Is(err, store.ErrStaleTask):
			return staleTaskResult(), nil
		case errors.Is(err, store.ErrDeliveryFiles):
			return rejectedToolResult("invalid_files", store.ErrDeliveryFiles.Error()), nil
		case errors.Is(err, store.ErrNotFound):
			return rejectedToolResult("not_editable", "任务不存在或已不在可执行状态，请刷新后核对。"), nil
		case errors.Is(err, store.ErrConflict):
			return rejectedToolResult("invalid_arguments", "任务状态无效。"), nil
		default:
			return "", err
		}
	}
	message := "已记录进度。"
	switch status {
	case store.TaskInProgress:
		message = "已开始处理。"
	case store.TaskPending:
		message = "已恢复待处理。"
	case store.TaskDone:
		if task.Status == store.TaskDone {
			message = "已提交，等待验收。"
			if !EnqueueReview(ctx, d, task, u.ID, store.TaskReviewEventKey(task.ID, task.Revision),
				fmt.Sprintf("「%s」提交了任务「%s」（%s）待你验收。", u.Name, task.Title, internalRef("任务", task.ID)),
				fmt.Sprintf("「%s」提交了任务「%s」（%s），你是指定验收人。", u.Name, task.Title, internalRef("任务", task.ID))) && d.Events != nil {
				message += " 部分验收提醒未能送达，可从工作中心查看。"
			}
		} else {
			publishReadyTasks(ctx, d, task, chain)
			notifyChain(ctx, d, u, chain)
			message = "已完成，任务已按完成策略归档。"
		}
	}
	return taskToolResult(ctx, task, message), nil
}

func taskToolResult(ctx context.Context, task *store.Task, message string) string {
	return completedToolResult(ctx, message, map[string]any{
		"task_id": task.ID, "status": task.Status, "revision": task.Revision,
	})
}
