package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The CTE reuses the monitor's live recipient/grant checks. Never copy
// evidence, invoice contents or group text into a reminder or new task.
const dayScopeSQL = followupScopeSQL + `,
 viewer AS (SELECT u.id,u.is_superadmin,EXISTS(SELECT 1 FROM effective_active a WHERE a.user_id=u.id
   AND a.action='review_expenses' AND a.target='_all') AS finance FROM users u WHERE u.id=$1 AND u.status='active' AND NOT u.is_worker),
 work AS (
 SELECT t.id,left(t.title,120) title,t.status,t.revision,t.deadline,t.priority,
  coalesce(t.submitted_at,t.updated_at) AS submitted,
  t.status<>'done' AND coalesce(t.deadline<now(),false) AS overdue,
  t.status='awaiting_input' AND t.assigner_id=$1 AS needs_input,
  CASE WHEN t.status='done' THEN 0 ELSE ` + unmetDependencyCountSQL + ` END AS remaining
 FROM tasks t
 WHERE (` + taskMineSQL + `) OR (t.status='awaiting_input' AND t.assigner_id=$1)
 OR ((` + taskAwaitingReviewSQL + `) AND NOT EXISTS (
 SELECT 1 FROM decision_items d WHERE d.owner_id=$1 AND d.kind='review'
 AND d.ref_type='task' AND d.ref_id=t.id AND d.status='closed' AND d.review_revision=t.revision))
 ),sources AS (
 SELECT 'task' AS kind,id,revision::bigint,title,status,deadline,overdue,needs_input,remaining,'' AS month,false AS team,
  CASE WHEN needs_input THEN 0 WHEN status='done' THEN 1 WHEN remaining>0 OR status='awaiting_input' THEN 6
  WHEN overdue THEN 2 WHEN deadline<=now()+interval '24 hours' THEN 3 ELSE 5 END AS rank,
  CASE WHEN status='done' THEN submitted ELSE deadline END sort_time,
  CASE priority WHEN 'high' THEN 0 WHEN 'normal' THEN 1 ELSE 2 END AS priority,false AS is_hint
 FROM work
 UNION ALL
 SELECT 'expense',e.id,e.revision,to_char(e.spent_on,'YYYY-MM-DD') || ' · 费用 #' || e.id,
 CASE WHEN e.checks @> '[{"kind":"returned"}]' THEN 'returned' ELSE 'pending' END,
 NULL,false,false,0,to_char(e.spent_on,'YYYY-MM'),e.owner_id<>$1,
 CASE WHEN e.checks @> '[{"kind":"returned"}]' OR e.checks @> '[{"kind":"resubmitted"}]' THEN 1 ELSE 4 END,
 e.updated_at,1,false FROM expenses e CROSS JOIN viewer v
 WHERE e.status='pending' AND (
 (e.owner_id=$1 AND NOT e.checks @> '[{"kind":"resubmitted"}]') OR
 (e.owner_id<>$1 AND NOT e.checks @> '[{"kind":"returned"}]' AND
 (v.finance OR (v.is_superadmin AND e.checks @> '[{"kind":"resubmitted"}]'))))
 UNION ALL
 SELECT 'material',m.id,(extract(epoch FROM m.updated_at)*1000000)::bigint,left(m.title,120),m.status,
 NULL,false,false,0,'',false,CASE WHEN m.status='needs_input' THEN 1 ELSE 4 END,m.updated_at,2,false
 FROM material_cases m WHERE m.owner_id=$1 AND m.status IN ('received','needs_input') AND m.task_id IS NULL AND m.worker_run_id IS NULL AND m.source<>'workflow'
 UNION ALL
 SELECT 'followup',id,(extract(epoch FROM event_at)*1000000)::bigint,
 left(group_title || ' · ' || coalesce(nullif(title,''),'群聊约定'),120),kind,
 NULL,false,false,0,'',false,CASE WHEN kind='risk' THEN 1 ELSE 4 END,event_at,1,is_hint FROM candidates WHERE review_id IS NULL
 ),day_items AS (
 SELECT sources.*,''::text AS source FROM sources WHERE EXISTS (SELECT 1 FROM viewer)
 UNION ALL
 SELECT 'custom',e.id,e.revision,e.title,'open',e.deadline,coalesce(e.deadline<now(),false),false,0,'',false,
 CASE WHEN e.deadline<now() THEN 2 WHEN e.deadline<=now()+interval '24 hours' THEN 3 ELSE 5 END,
 coalesce(e.deadline,e.updated_at),1,false,e.source
 FROM day_entries e JOIN viewer v ON v.id=e.user_id WHERE e.closed_at IS NULL
 )`

func (i DailyWorkItem) action() string {
	switch i.Kind {
	case "custom":
		return "自建 · " + i.Source
	case "material":
		if i.Status == "needs_input" {
			return "补充材料"
		}
		return "处理文件"
	case "expense":
		if i.Status == "returned" {
			return "补充说明"
		}
		if i.Team {
			return "财务复核"
		}
		return "核对费用"
	case "followup":
		if i.Status == "risk" {
			return "核对风险"
		}
		return "群聊跟进"
	case "task":
		switch {
		case i.NeedsInput:
			return "需要补充"
		case i.Status == TaskDone:
			return "等待验收"
		case i.Remaining > 0:
			return "等待前置"
		case i.Status == TaskAwaitingInput:
			return "等待补充"
		case i.Overdue:
			return "已逾期"
		case i.Status == TaskInProgress:
			return "进行中"
		}
	}
	return "待处理"
}

type DayDelay struct {
	Kind     string     `json:"kind"`
	ID       int64      `json:"id"`
	Revision int64      `json:"revision"`
	Until    *time.Time `json:"until,omitempty"`
}

func (s *Store) DelayDayItem(ctx context.Context, user int64, d DayDelay) error {
	if d.ID <= 0 || d.Revision <= 0 || user <= 0 {
		return ErrConflict
	}
	const source = dayScopeSQL + `,wanted AS (SELECT id,kind,revision FROM day_items WHERE kind=$2 AND id=$3 AND revision=$4) `
	if d.Until == nil {
		tag, err := s.pool.Exec(ctx, source+`DELETE FROM day_reminders r USING wanted w WHERE user_id=$1 AND r.kind=w.kind AND r.source_id=w.id AND r.version=w.revision`, user, d.Kind, d.ID, d.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		return nil
	}
	now := time.Now()
	if !d.Until.After(now) || d.Until.Sub(now) > 31*24*time.Hour {
		return ErrConflict
	}
	tag, err := s.pool.Exec(ctx, source+`INSERT INTO day_reminders(user_id,kind,source_id,version,remind_at)
 SELECT $1,kind,id,revision,$5 FROM wanted
 ON CONFLICT(user_id,kind,source_id) DO UPDATE SET id=DEFAULT,remind_at=excluded.remind_at,version=excluded.version,retry_at=now(),attempts=0`,
		user, d.Kind, d.ID, d.Revision, *d.Until)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

// Claim only a short lease. The notification receipt protects against a
// duplicate dispatch if the process exits after delivery but before deletion.
type DueDayReminder struct{ ID, UserID int64 }

func (s *Store) DueDayReminders(ctx context.Context) ([]DueDayReminder, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,user_id FROM day_reminders WHERE remind_at<=now() AND retry_at<=now() ORDER BY remind_at,id LIMIT 30`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[DueDayReminder])
}

func (s *Store) ClaimDayReminder(ctx context.Context, r DueDayReminder) (string, error) {
	var kind *string
	var id *int64
	var title *string
	err := s.pool.QueryRow(ctx, dayScopeSQL+`,claimed AS (
 UPDATE day_reminders SET retry_at=now()+interval '5 minutes',attempts=attempts+1
 WHERE id=$2 AND user_id=$1 AND remind_at<=now() AND retry_at<=now()
 RETURNING kind,source_id,version,attempts,remind_at)
 SELECT w.kind,w.id,w.title FROM claimed c LEFT JOIN day_items w ON w.kind=c.kind
 AND w.id=c.source_id AND w.revision=c.version AND c.attempts<=4 AND c.remind_at>now()-interval '1 day'`, r.UserID, r.ID).Scan(&kind, &id, &title)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if kind == nil {
		return "", s.FinishDayReminder(ctx, r)
	}
	if *kind == "followup" {
		return "稍后提醒 · " + *title + "。在群聊跟进中核对。", nil
	}
	return "稍后提醒 · " + *title + "。在今日待办中继续处理。", nil
}
func (s *Store) FinishDayReminder(ctx context.Context, r DueDayReminder) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM day_reminders WHERE user_id=$1 AND id=$2`, r.UserID, r.ID)
	return err
}

func (s *Store) DayMaterial(ctx context.Context, user, id int64) (*MaterialCase, error) {
	if id <= 0 || user <= 0 {
		return nil, ErrNotFound
	}
	items, err := s.materialCases(ctx, user, false, 1, id)
	if err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, ErrNotFound
	}
	m := items[0]
	if m.Source == "workflow" || m.TaskID != nil || m.WorkerRunID != nil || m.Status != MaterialReceived && m.Status != MaterialNeedsInput {
		return nil, ErrNotFound
	}
	return m, nil
}

// Acknowledge an unattached intake without altering files or closing tasks.
func (s *Store) CompleteDayMaterial(ctx context.Context, user, id, rev int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE material_cases SET status='completed',completed_at=now(),updated_at=now()
 WHERE id=$2 AND owner_id=$1 AND (extract(epoch FROM updated_at)*1000000)::bigint=$3
 AND status IN ('received','needs_input') AND task_id IS NULL AND worker_run_id IS NULL AND source<>'workflow'`, user, id, rev)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}
