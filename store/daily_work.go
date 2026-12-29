package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// DueReportUsers is only a prefilter. ClaimAutomationRunUntil still owns
// leases, retry limits and the decision to execute. A user added mid-period
// can receive the current report without reopening anyone else's delivery.
func (s *Store) DueReportUsers(ctx context.Context, key, occurrence string, now time.Time, adminsOnly bool) ([]*User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users u
		WHERE u.status='active' AND NOT u.is_worker AND (NOT $3::boolean OR u.is_superadmin)
		  AND NOT EXISTS (
		    SELECT 1 FROM automation_runs a
		    WHERE a.automation_key=$1 AND a.occurrence_key=$2 AND a.subject_id=u.id AND (
		      a.status='done' OR (a.status='failed' AND (a.outcome<>'' OR a.attempts >= $6))
		      OR (a.status='processing' AND a.claimed_at > $5)
		      OR a.available_at > $4))
		ORDER BY u.id`, key, occurrence, adminsOnly, now, now.Add(-automationRunLease), automationRunMaxAttempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*User, error) { return scanUser(row) })
}

type DailyWork struct {
	Total, Overdue, Input, Review, Blocked int
	Items                                  []DailyWorkItem
}

// UnmetTaskCounts loads only the number of blockers. Reminder recipients
// need not have access to the tasks that block their own work.
func (s *Store) UnmetTaskCounts(ctx context.Context, ids []int64) (map[int64]int, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT t.id, `+unmetDependencyCountSQL+` FROM tasks t WHERE t.id=ANY($1::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[int64]int, len(ids))
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}

type DailyWorkItem struct {
	ID                  int64
	Title, Status       string
	Deadline            *time.Time
	Overdue, NeedsInput bool
	Remaining           int
}

// DailyWorkFor is personal even for administrators. Include only work the
// recipient owns, helps with, needs to unblock, or is asked to review.
// Dismissals apply to a single revision. Compute totals before limiting
// details and never load task bodies, conversations or dependency titles.
func (s *Store) DailyWorkFor(ctx context.Context, userID int64, limit int) (*DailyWork, error) {
	if userID <= 0 || limit <= 0 || limit > 100 {
		return nil, ErrConflict
	}
	rows, err := s.pool.Query(ctx, `
		WITH work AS MATERIALIZED (
		  SELECT t.id, left(t.title, 120) AS title, t.status, t.deadline, t.priority,
		         coalesce(t.submitted_at,t.updated_at) AS submitted,
		         t.status<>'done' AND coalesce(t.deadline < now(),false) AS overdue,
		         t.status='awaiting_input' AND t.assigner_id=$1 AS needs_input,
		         CASE WHEN t.status='done' THEN 0 ELSE `+unmetDependencyCountSQL+` END AS remaining
		  FROM tasks t
		  WHERE (`+taskMineSQL+`) OR (t.status='awaiting_input' AND t.assigner_id=$1)
		     OR ((`+taskAwaitingReviewSQL+`) AND NOT EXISTS (
		       SELECT 1 FROM decision_items d WHERE d.owner_id=$1 AND d.kind='review'
		         AND d.ref_type='task' AND d.ref_id=t.id AND d.status='closed'
		         AND d.review_revision=t.revision))
		)
		SELECT id, title, status, deadline, overdue, needs_input, remaining, count(*) OVER (),
		       count(*) FILTER (WHERE overdue) OVER (), count(*) FILTER (WHERE needs_input) OVER (),
		       count(*) FILTER (WHERE status='done') OVER (), count(*) FILTER (WHERE remaining>0) OVER ()
		FROM work
		ORDER BY CASE WHEN needs_input THEN 0 WHEN status='done' THEN 1
		              WHEN remaining>0 OR status='awaiting_input' THEN 5
		              WHEN overdue THEN 2 WHEN deadline<=now()+interval '24 hours' THEN 3 ELSE 4 END,
		         CASE WHEN status='done' THEN submitted ELSE deadline END NULLS LAST,
		         CASE priority WHEN 'high' THEN 0 WHEN 'normal' THEN 1 ELSE 2 END, id
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var work DailyWork
	for rows.Next() {
		var item DailyWorkItem
		if err := rows.Scan(&item.ID, &item.Title, &item.Status, &item.Deadline, &item.Overdue,
			&item.NeedsInput, &item.Remaining, &work.Total, &work.Overdue, &work.Input, &work.Review, &work.Blocked); err != nil {
			return nil, err
		}
		work.Items = append(work.Items, item)
	}
	return &work, rows.Err()
}
