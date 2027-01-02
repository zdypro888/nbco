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
	FollowupHints int             `json:"followup_hints,omitempty"`
	Followups     int             `json:"followups,omitempty"`
	Sources       []string        `json:"sources,omitempty"`
	SourceFilter  string          `json:"source_filter,omitempty"`
	Total         int             `json:"total"`
	Overdue       int             `json:"overdue"`
	Input         int             `json:"input"`
	Review        int             `json:"review"`
	Blocked       int             `json:"blocked"`
	Later         int             `json:"later"`
	Items         []DailyWorkItem `json:"items"`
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
	SubmittedAt *time.Time `json:"submitted_at,omitempty"`
	Source      string     `json:"source,omitempty"`
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	Revision    int64      `json:"revision"`
	Title       string     `json:"title"`
	Status      string     `json:"status"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	Overdue     bool       `json:"overdue,omitempty"`
	NeedsInput  bool       `json:"needs_input,omitempty"`
	Remaining   int        `json:"remaining,omitempty"`
	Month       string     `json:"month,omitempty"`
	Team        bool       `json:"team,omitempty"`
	Until       *time.Time `json:"until,omitempty"`
	Action      string     `json:"action"`
}

// DailyWorkFor is personal even for administrators. Include only work the
// recipient owns, helps with, needs to unblock, or is asked to review.
// Dismissals apply to a single revision. Compute totals before limiting
// details and never load task bodies, conversations or dependency titles.
func (s *Store) DailyWorkFor(ctx context.Context, userID int64, limit int) (*DailyWork, error) {
	return s.Today(ctx, userID, limit, 0, false)
}

func (s *Store) Today(ctx context.Context, userID int64, limit, offset int, later bool) (*DailyWork, error) {
	return s.TodayForSource(ctx, userID, limit, offset, later, "")
}

// Filter before counts and pagination. Only labels are returned, never
// private notes or the integration's external identifiers.
func (s *Store) TodayForSource(ctx context.Context, userID int64, limit, offset int, later bool, source string) (*DailyWork, error) {
	source = daySource(source)
	if userID <= 0 || limit < 1 || limit > 100 || offset < 0 || offset > 1000000 || source != "" && !dayLabel(source, 32) {
		return nil, ErrConflict
	}
	rows, err := s.pool.Query(ctx, dayScopeSQL+`,
 visible AS MATERIALIZED(
 SELECT w.*,d.remind_at FROM day_items w LEFT JOIN day_reminders d ON d.user_id=$1
 AND d.kind=w.kind AND d.source_id=w.id AND d.version=w.revision AND d.remind_at>now()
 WHERE $5::text='' OR w.source=$5
 ),live AS MATERIALIZED(
 -- Unmarked risks remain in the private follow-up inbox, without competing
 -- with real work for page slots. Honour existing personal reminder choices.
 SELECT * FROM visible WHERE NOT is_hint OR remind_at IS NOT NULL
 ),counts AS (
 SELECT (SELECT count(*) FROM visible WHERE is_hint AND remind_at IS NULL),
  count(*) FILTER(WHERE kind='followup' AND remind_at IS NULL),
  count(*) FILTER(WHERE remind_at IS NULL),
  count(*) FILTER(WHERE remind_at IS NULL AND overdue),
  count(*) FILTER(WHERE remind_at IS NULL AND needs_input),
  count(*) FILTER(WHERE remind_at IS NULL AND kind='task' AND status='done'),
  count(*) FILTER(WHERE remind_at IS NULL AND remaining>0),
  count(remind_at),ARRAY(SELECT DISTINCT source FROM day_items WHERE source<>'' ORDER BY source LIMIT 100) FROM live
 ),page AS (
 SELECT * FROM live WHERE (remind_at IS NOT NULL)=$4 ORDER BY remind_at,rank,sort_time NULLS LAST,priority,kind,id LIMIT $2 OFFSET $3
 )
 SELECT counts.*,p.id,p.kind,p.revision,p.title,p.status,p.deadline,p.overdue,p.needs_input,p.remaining,p.month,p.team,p.remind_at,coalesce(p.source,''),t.submitted_at
 FROM counts LEFT JOIN page p ON true
 LEFT JOIN tasks t ON p.kind='task' AND p.status='done' AND t.id=p.id
 ORDER BY p.remind_at,p.rank,p.sort_time NULLS LAST,p.priority,p.kind,p.id`, userID, limit, offset, later, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	work := DailyWork{Items: []DailyWorkItem{}, SourceFilter: source}
	for rows.Next() {
		var item DailyWorkItem
		var id *int64
		var kind, title, status, month *string
		var rev *int64
		var remaining *int
		var overdue, input, team *bool
		if err := rows.Scan(&work.FollowupHints, &work.Followups, &work.Total, &work.Overdue, &work.Input, &work.Review, &work.Blocked, &work.Later, &work.Sources, &id, &kind, &rev, &title, &status, &item.Deadline, &overdue, &input, &remaining, &month, &team, &item.Until, &item.Source, &item.SubmittedAt); err != nil {
			return nil, err
		}
		if id == nil {
			continue
		}
		item.ID, item.Kind, item.Revision, item.Title, item.Status, item.Overdue, item.NeedsInput, item.Remaining, item.Month, item.Team = *id, *kind, *rev, *title, *status, *overdue, *input, *remaining, *month, *team
		item.Action = item.action()
		work.Items = append(work.Items, item)
	}
	return &work, rows.Err()
}
