package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// TaskBoardQuery pages the work visible to one viewer. Role narrows that scope.
type TaskBoardQuery struct {
	Filter, Role, Search  string
	ProjectID, AssigneeID int64
	Limit, Offset         int
}

type TaskBoard struct {
	Tasks     []*Task
	Counts    map[string]int
	Remaining map[int64]int
	AsOf      time.Time
}

var ErrTaskBoardQuery = errors.New("无效的任务筛选或分页参数")

// Shared with personal summaries. A watcher observes a task but is never
// responsible for doing it. A reviewer acts only after submission.
const taskContributorSQL = `(t.assignee_id = $1 OR EXISTS (
     SELECT 1 FROM task_participants tp
     WHERE tp.task_id = t.id AND tp.user_id = $1 AND tp.role = 'collaborator'))`

const taskMineSQL = `t.status IN ('pending','in_progress','awaiting_input') AND ` + taskContributorSQL

const unmetDependencyCountSQL = `CASE WHEN cardinality(t.depends_on) > 0 THEN
    (SELECT count(*) FROM tasks d WHERE d.id = ANY(t.depends_on) AND d.status <> 'accepted')
    ELSE 0 END`

// Submitted work stays visible to its contributors. Watching a task does
// not put it into the default inbox. The explicit participant view includes
// watchers and reviewers, and authorized deep links can resolve those rows.
const taskBoardSQL = `
WITH visible AS (
 SELECT t.id, t.status, t.deadline, t.updated_at, t.submitted_at, t.priority,
        t.status IN ('pending','in_progress','awaiting_input') AS active,
        t.status IN ('accepted','cancelled','split') AS history,
        t.status = 'done' AND ` + taskContributorSQL + ` AS submitted,
        t.status = 'done' AND ($2 OR ` + taskAwaitingReviewSQL + `) AS review,
        ` + unmetDependencyCountSQL + ` AS remaining
 FROM tasks t
 WHERE (
   ($2::boolean AND $3 = 'all')
   OR ($3 IN ('all','assigned') AND t.assigner_id = $1 AND t.assignee_id <> $1)
   OR ($3 IN ('all','mine') AND ` + taskContributorSQL + `)
   OR ($3 = 'all' AND ` + taskAwaitingReviewSQL + `)
   OR (($3 = 'watching' OR ($3='all' AND $8::bigint > 0)) AND EXISTS (
     SELECT 1 FROM task_participants tp WHERE tp.task_id=t.id AND tp.user_id=$1 AND tp.role IN ('watcher','reviewer')))
 ) AND ($8::bigint = 0 OR t.id = $8)
   AND ($9::bigint = 0 OR t.project_id = $9)
   AND ($10::bigint = 0 OR t.assignee_id = $10)
   AND ($4 = '' OR t.id::text = $4 OR strpos(lower(t.title), lower($4)) > 0
        OR EXISTS (SELECT 1 FROM users u WHERE u.id IN (t.assignee_id,t.assigner_id)
                   AND strpos(lower(u.name),lower($4)) > 0))
), flags AS MATERIALIZED (
 SELECT *,
   active AND deadline < now() AS overdue,
   active AND deadline >= now() AND deadline <= now() + interval '24 hours' AS soon,
   active AND remaining > 0 AS blocked,
   status = 'awaiting_input' AS input
 FROM visible
), page AS (
 SELECT id, remaining FROM flags
 WHERE CASE $5 WHEN 'all' THEN NOT history WHEN 'history' THEN history
     WHEN 'overdue' THEN overdue WHEN 'soon' THEN soon WHEN 'input' THEN input
     WHEN 'blocked' THEN blocked WHEN 'review' THEN review WHEN 'submitted' THEN submitted END
 ORDER BY
   CASE WHEN overdue THEN 0 WHEN input THEN 1 WHEN blocked THEN 2
        WHEN review THEN 3 WHEN soon THEN 4 ELSE 5 END,
   CASE WHEN history THEN updated_at END DESC,
   CASE WHEN status='done' THEN coalesce(submitted_at, updated_at) ELSE deadline END NULLS LAST,
   CASE priority WHEN 'high' THEN 0 WHEN 'normal' THEN 1 ELSE 2 END,
   updated_at DESC, id DESC
 LIMIT $6 OFFSET $7
)
SELECT now(), jsonb_build_object(
   'all', count(*) FILTER (WHERE NOT history), 'history', count(*) FILTER (WHERE history),
   'overdue', count(*) FILTER (WHERE overdue), 'soon', count(*) FILTER (WHERE soon),
   'blocked', count(*) FILTER (WHERE blocked), 'input', count(*) FILTER (WHERE input),
   'review', count(*) FILTER (WHERE review), 'submitted', count(*) FILTER (WHERE submitted)),
   (SELECT coalesce(jsonb_agg(jsonb_build_object('id', id, 'remaining', remaining)), '[]') FROM page)
FROM flags`

// TaskBoardPage counts before pagination. Resolve only the selected IDs to
// full rows within the same read snapshot, even if a review is racing us.
func (s *Store) TaskBoardPage(ctx context.Context, viewer *User, q TaskBoardQuery) (*TaskBoard, error) {
	if q.Filter == "" {
		q.Filter = "all"
	}
	if q.Role == "" {
		q.Role = "all"
	}
	q.Search = strings.TrimSpace(q.Search)
	switch q.Filter {
	case "all", "history", "overdue", "input", "blocked", "review", "submitted", "soon":
	default:
		return nil, ErrTaskBoardQuery
	}
	if viewer == nil || viewer.ID <= 0 || (q.Role != "all" && q.Role != "mine" && q.Role != "assigned" && q.Role != "watching") ||
		q.ProjectID < 0 || q.AssigneeID < 0 || !utf8.ValidString(q.Search) || strings.IndexByte(q.Search, 0) >= 0 ||
		utf8.RuneCountInString(q.Search) > 120 || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 {
		return nil, ErrTaskBoardQuery
	}
	// A link from a decision/material must resolve one exact task even
	// if many unrelated titles mention the same number.
	var exactID int64
	if raw, ok := strings.CutPrefix(q.Search, "#"); ok {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			exactID, q.Search = id, ""
		}
	}
	board := &TaskBoard{Remaining: make(map[int64]int)}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var page []struct {
			ID        int64
			Remaining int
		}
		if err := tx.QueryRow(ctx, taskBoardSQL, viewer.ID, viewer.IsSuperadmin, q.Role, q.Search, q.Filter, q.Limit, q.Offset, exactID, q.ProjectID, q.AssigneeID).
			Scan(&board.AsOf, &board.Counts, &page); err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		ids := make([]int64, len(page))
		for i, item := range page {
			ids[i] = item.ID
			board.Remaining[item.ID] = item.Remaining
		}
		rows, err := tx.Query(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ANY($1::bigint[]) ORDER BY array_position($1,id)`, ids)
		if err != nil {
			return err
		}
		board.Tasks, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Task, error) { return scanTask(row) })
		return err
	})
	if err != nil {
		return nil, err
	}
	return board, nil
}
