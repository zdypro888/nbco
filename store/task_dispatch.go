package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/zdypro888/ihtml/progress"
	"github.com/zdypro888/nbco/workerproto"
)

// Paused applies only to future dispatch. A cancelled run may keep its
// previous hold timestamp for audit and for a replacement in the same tx.
func (r *WorkerRun) Paused() bool {
	return r != nil && r.DispatchPausedAt != nil && (r.Status == WorkerRunQueued || r.Status == WorkerRunRetryWait)
}

func (r *WorkerRun) DispatchLabel() string {
	if r.Paused() {
		return "已暂停派发"
	}
	return r.Status
}

func canManageDispatch(t *Task, actor *User) bool {
	return t != nil && actor != nil && actor.ID > 0 && actor.Status == UserActive && !actor.IsWorker &&
		(t.AssignerID == actor.ID || actor.IsSuperadmin)
}

// Dispatch is a short-lived view of a task-linked agent run. It grants no
// authority on its own. Commands and executions with a live lease cannot be
// replayed by controls in the task board or chat.
func (r *WorkerRun) Dispatch(t *Task, actor *User, now time.Time) progress.Dispatch {
	if r == nil || !canManageDispatch(t, actor) || (t.Status != TaskPending && t.Status != TaskInProgress) ||
		r.TaskID == nil || *r.TaskID != t.ID || r.TaskRevision == nil || *r.TaskRevision != t.Revision ||
		r.WorkerID != t.AssigneeID || r.Executor != workerproto.ExecutorAgent || r.ClaimID != "" ||
		r.Failures >= workerMaxFailures {
		return progress.Dispatch{}
	}
	return progress.Dispatch{
		ID:      strconv.FormatInt(t.ID, 10),
		Version: fmt.Sprintf("%d.%d.%d.%d", t.Revision, r.ID, r.Attempts, r.UpdatedAt.UnixMicro()),
		State:   r.Status, Paused: r.Paused(),
		Retryable: r.Status == WorkerRunRetryWait && r.Failures > 0 && r.AvailableAt.After(now),
	}
}

// ControlTaskDispatch updates the existing execution, never a second attempt.
// Recheck identity and lock the task before its run, just like the poller.
func (s *Store) ControlTaskDispatch(ctx context.Context, actorID int64, control progress.Control) error {
	taskID, err := strconv.ParseInt(control.ID, 10, 64)
	if err != nil || taskID <= 0 || strconv.FormatInt(taskID, 10) != control.ID {
		return ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	task, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskCols+` FROM tasks WHERE id=$1 FOR UPDATE`, taskID))
	if err != nil {
		return err
	}
	actor, err := scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id=$1 FOR SHARE`, actorID))
	if err != nil {
		return err
	}
	if !canManageDispatch(task, actor) {
		return ErrForbidden
	}
	run, err := scanWorkerRun(tx.QueryRow(ctx, `SELECT `+workerRunCols+` FROM worker_runs
        WHERE task_id=$1 AND status IN ('queued','retry_wait') ORDER BY id DESC LIMIT 1 FOR UPDATE`, taskID))
	if errors.Is(err, ErrNotFound) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	change, err := run.Dispatch(task, actor, time.Now()).Next(control)
	if err != nil {
		return ErrConflict
	}
	// A changed timestamp is the compare-and-swap version, even for two
	// transitions committed within the same clock tick. Keep the backoff
	// deadline on resume unless the user explicitly advanced a retry.
	tag, err := tx.Exec(ctx, `UPDATE worker_runs SET
        dispatch_paused_at=CASE WHEN $2 THEN clock_timestamp() ELSE NULL END,
        available_at=CASE WHEN $3 THEN clock_timestamp() ELSE available_at END,
        updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond')
        WHERE id=$1 AND (NOT $3 OR available_at>clock_timestamp())
          AND EXISTS (SELECT 1 FROM users WHERE id=$4 AND status='active' AND is_worker)`,
		run.ID, change.Paused, change.RetryNow, run.WorkerID)
	if err != nil {
		return wrapErr(err)
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	note := map[string]string{
		progress.Pause:  "已暂停派发，工作机暂不能领取。",
		progress.Resume: "已恢复派发，仍按原计划等待工作机领取。",
		progress.Retry:  "已提前下次重试时间，等待工作机领取。",
	}[control.Action]
	if _, err := tx.Exec(ctx, `INSERT INTO task_progress(task_id,author_id,content) VALUES ($1,$2,$3)`,
		taskID, actorID, fmt.Sprintf("执行 #%d · %s", run.ID, note)); err != nil {
		return wrapErr(err)
	}
	return tx.Commit(ctx)
}
