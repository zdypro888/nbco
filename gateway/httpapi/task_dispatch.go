package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zdypro888/ihtml/progress"

	"github.com/zdypro888/nbco/store"
)

// The chat panel uses the same scoped, paginated board as the work center.
// Expose just the queue facts, not prompts, file bodies or execution results.
func taskJobs(tasks []taskJSON, viewer *store.User, asOf time.Time) progress.JobPage {
	page := progress.JobPage{Items: make([]progress.Job, 0, len(tasks))}
	for _, t := range tasks {
		job := progress.Job{ID: strconv.FormatInt(t.ID, 10), Version: strconv.FormatInt(t.Revision, 10),
			Title: fmt.Sprintf("#%d %s", t.ID, truncateRunes(t.Title, 110)), Summary: t.AssigneeName, Open: "details"}
		p := progress.Snapshot{Message: "待处理", UpdatedAt: t.UpdatedAt}
		if t.LatestProgressAt != nil && t.LatestProgressAt.After(p.UpdatedAt) {
			p.UpdatedAt = *t.LatestProgressAt
		}
		switch t.Status {
		case store.TaskDone:
			p.Message = "已提交，等待验收"
			canReview := viewer.IsSuperadmin || t.AssignerID == viewer.ID && t.AssigneeID != viewer.ID
			for _, part := range t.Participants {
				if part.UserID == viewer.ID && part.Role == store.TaskParticipantReviewer {
					canReview = true
				}
			}
			if canReview {
				job.Open = "review"
			}
		case store.TaskAwaitingInput:
			p.Message = "待补充信息"
		case store.TaskPending, store.TaskInProgress:
			if t.Status == store.TaskInProgress {
				p.Message = "进行中"
			}
			if t.RemainingDependencies > 0 {
				p.WaitReason = fmt.Sprintf("还有 %d 项前置任务未验收", t.RemainingDependencies)
			}
			if run := t.Execution; run != nil && run.TaskRevision != nil && *run.TaskRevision == t.Revision && run.WorkerID == t.AssigneeID {
				if run.UpdatedAt.After(p.UpdatedAt) {
					p.UpdatedAt = run.UpdatedAt
				}
				if run.DispatchVersion != "" {
					job.Version = run.DispatchVersion
					job.Actions = run.DispatchActions
				}
				switch {
				case run.DispatchPaused:
					p.Message = "已暂停派发"
				case run.Status == store.WorkerRunClaimed:
					p.State = "running"
					p.Message = "工作机已领取"
					// A successful claim sets available_at to its start time.
					// Heartbeats can advance updated_at without new progress.
					if t.latestProgressAuthor == run.WorkerID && t.LatestProgressAt != nil && !t.LatestProgressAt.Before(run.AvailableAt) && t.LatestProgress != "" {
						p.Message = truncateRunes(t.LatestProgress, 128)
						p.UpdatedAt = *t.LatestProgressAt
					}
				case run.Status == store.WorkerRunRetryWait && run.AvailableAt.After(asOf):
					p.Message = "等待重试"
					p.RetryAt = &run.AvailableAt
				case run.Status == store.WorkerRunQueued || run.Status == store.WorkerRunRetryWait:
					p.Message = "等待工作机领取"
				}
				if run.Attempts > 0 {
					p.Counters = []progress.Counter{{Label: "尝试", Current: int64(run.Attempts), Unit: "次"}}
				}
			}
		}
		if snapshot, ok := progress.Normalize(p); ok {
			job.Progress = &snapshot
		}
		page.Items = append(page.Items, job)
	}
	return page
}

func (s *Server) handleTaskDispatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor := s.requireUser(w, r)
	if actor == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	var body struct {
		Version string `json:"version"`
		Action  string `json:"action"`
	}
	if err != nil || decodeJSONLimit(w, r, &body, 1024) != nil || body.Version == "" || len(body.Version) > 128 ||
		(body.Action != progress.Pause && body.Action != progress.Resume && body.Action != progress.Retry) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的派发操作或版本。"})
		return
	}
	control := progress.Control{ID: strconv.FormatInt(id, 10), Version: body.Version, Action: body.Action}
	switch err := s.store.ControlTaskDispatch(r.Context(), actor.ID, control); {
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务不存在或无权调整派发。"})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已变化，请刷新后核对派发状态。"})
	case err != nil:
		slog.Error("调整任务派发失败", "user", actor.ID, "task", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能确认派发结果，请刷新后核对。"})
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
