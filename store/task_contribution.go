package store

import (
	"context"
	"errors"
	"strings"
)

var ErrTaskBlocked = errors.New("任务的前置工作尚未验收")
var ErrStaleTask = errors.New("任务版本已变化")
var ErrDeliveryFiles = errors.New("仅在交付时可附上最多 10 个不同的本人文件")

// ContributeTask records an authenticated contributor's progress, execution
// state or delivery. Empty status means a progress note only. Progress notes
// do not invalidate the revision or disturb a running worker lease.
func (s *Store) ContributeTask(ctx context.Context, id, actorID, revision int64, status, note string, fileIDs ...int64) (*Task, []*Task, error) {
	if actorID <= 0 || revision < 0 {
		return nil, nil, ErrForbidden
	}
	if len(fileIDs) > 10 || (status != TaskDone && len(fileIDs) != 0) {
		return nil, nil, ErrDeliveryFiles
	}
	note = strings.TrimSpace(note)
	switch status {
	case "":
		if note == "" {
			return nil, nil, ErrConflict
		}
	case TaskPending, TaskInProgress, TaskDone:
	default:
		return nil, nil, ErrConflict
	}
	return s.contributeTask(ctx, id, actorID, revision, status, note, true, fileIDs...)
}

func (s *Store) contributeTask(ctx context.Context, id, actorID, revision int64, status, note string, record bool, fileIDs ...int64) (*Task, []*Task, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Lock before reading participants in a new statement. A role change
	// committed while waiting for the row lock must take effect here.
	current, err := scanTask(tx.QueryRow(ctx,
		`SELECT `+taskCols+` FROM tasks WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return nil, nil, err
	}
	if actorID != 0 {
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM users u WHERE u.id=$1 AND u.status='active' AND
			(u.id=$2 OR EXISTS (SELECT 1 FROM task_participants
				WHERE task_id=$3 AND user_id=u.id AND role='collaborator'))
		)`, actorID, current.AssigneeID, id).Scan(&allowed); err != nil {
			return nil, nil, err
		}
		if !allowed {
			return nil, nil, ErrForbidden
		}
	}
	if revision > 0 && revision != current.Revision {
		return nil, nil, ErrStaleTask
	}
	if current.Status != TaskPending && current.Status != TaskInProgress &&
		!(status == "" && current.Status == TaskAwaitingInput) {
		return nil, nil, ErrNotFound
	}
	if len(current.DependsOn) > 0 && (status == TaskInProgress || status == TaskDone) {
		var blocked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM tasks WHERE id=ANY($1) AND status<>'accepted'
		)`, current.DependsOn).Scan(&blocked); err != nil {
			return nil, nil, err
		}
		if blocked {
			return nil, nil, ErrTaskBlocked
		}
	}
	task := current
	var chain []*Task
	var summary string
	switch status {
	case TaskDone:
		// A delivery is output. Attaching inputs here would revise the task
		// and wake a worker before the submit operation commits.
		if len(fileIDs) != 0 {
			tag, err := tx.Exec(ctx, `INSERT INTO task_artifacts (task_id, file_id, created_by, caption)
				SELECT $1, f.id, $3, '交付文件' FROM files f
				WHERE f.id = ANY($2::bigint[]) AND f.created_by = $3`, id, fileIDs, actorID)
			if err != nil {
				return nil, nil, wrapErr(err)
			}
			if tag.RowsAffected() != int64(len(fileIDs)) {
				return nil, nil, ErrDeliveryFiles
			}
		}
		task, chain, err = submitTaskTx(ctx, tx, current, actorID)
		if err != nil {
			return nil, nil, err
		}
		summary = "已提交，等待验收。"
		if task.Status == TaskAccepted {
			summary = "已完成并归档。"
		}
	case TaskPending, TaskInProgress:
		if current.Status != status {
			task, err = updateTaskStatusTx(ctx, tx, current, status)
			if err != nil {
				return nil, nil, err
			}
			summary = "已开始处理。"
			if status == TaskPending {
				summary = "已恢复待处理。"
			}
		}
	}
	if record {
		content := strings.TrimSpace(summary + "\n" + note)
		if content != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO task_progress (task_id,author_id,content)
				VALUES ($1,$2,$3)`, id, actorID, content); err != nil {
				return nil, nil, wrapErr(err)
			}
		}
	}
	return task, chain, tx.Commit(ctx)
}
