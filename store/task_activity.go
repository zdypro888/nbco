package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The activity feed is a view of task content. File paths, claim IDs and
// the uploading user's private file library never leave the store.
type TaskActivity struct {
	Revision       int64              `json:"revision"`
	Progress       []TaskActivityNote `json:"progress,omitempty"`
	NextBefore     int64              `json:"next_before,omitempty"`
	Files          []TaskActivityFile `json:"files,omitempty"`
	NextFileBefore int64              `json:"next_file_before,omitempty"`
	Checklist      []TaskActivityItem `json:"checklist,omitempty"`
}

type TaskActivityNote struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

type TaskActivityFile struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size_bytes"`
	Caption string `json:"caption"`
	Output  bool   `json:"output"`
}

type TaskActivityItem struct {
	Item string `json:"item"`
	Done bool   `json:"done"`
}

// TaskActivityForUser reads visibility, revision and content in one snapshot.
// A cursor continues just that stream so expanding history won't repeat files.
func (s *Store) TaskActivityForUser(ctx context.Context, taskID, userID, before, fileBefore int64) (*TaskActivity, error) {
	const pageSize = 20
	var a TaskActivity
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT t.revision FROM tasks t
			JOIN users u ON u.id=$2 AND u.status='active'
			WHERE t.id=$1 AND (u.is_superadmin OR u.id IN (t.assigner_id,t.assignee_id)
				OR EXISTS (SELECT 1 FROM task_participants p WHERE p.task_id=t.id AND p.user_id=u.id))`,
			taskID, userID).Scan(&a.Revision)
		if err != nil {
			return wrapErr(err)
		}
		if fileBefore == 0 {
			rows, err := tx.Query(ctx, `SELECT p.id,coalesce(u.name,''),p.content,p.created_at
				FROM task_progress p LEFT JOIN users u ON u.id=p.author_id
				WHERE p.task_id=$1 AND ($2::bigint=0 OR p.id<$2)
				ORDER BY p.id DESC LIMIT $3`, taskID, before, pageSize+1)
			if err != nil {
				return err
			}
			a.Progress, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TaskActivityNote])
			if err != nil {
				return err
			}
			if len(a.Progress) > pageSize {
				a.Progress = a.Progress[:pageSize]
				a.NextBefore = a.Progress[pageSize-1].ID
			}
		}
		if before != 0 {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON (f.id) f.id, f.original_name, f.size_bytes, ref.caption, ref.output
			FROM (
				SELECT file_id, caption, true AS output, id FROM task_artifacts WHERE task_id=$1
				UNION ALL
				SELECT file_id, caption, false, id FROM task_attachments WHERE task_id=$1
			) ref JOIN files f ON f.id=ref.file_id
			WHERE $2::bigint=0 OR f.id<$2
			ORDER BY f.id DESC, ref.output DESC, ref.id DESC LIMIT $3`, taskID, fileBefore, pageSize+1)
		if err != nil {
			return err
		}
		a.Files, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TaskActivityFile])
		if err != nil {
			return err
		}
		if len(a.Files) > pageSize {
			a.Files = a.Files[:pageSize]
			a.NextFileBefore = a.Files[pageSize-1].ID
		}
		if fileBefore != 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `SELECT item,done FROM task_checklist WHERE task_id=$1 ORDER BY position`, taskID)
		if err != nil {
			return err
		}
		a.Checklist, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TaskActivityItem])
		return err
	})
	if err != nil {
		return nil, err
	}
	return &a, nil
}
