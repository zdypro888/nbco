package store

import "context"

// WorkResult separates the live queue, explicit review events and independent
// Worker jobs. They overlap in time and must not be added into a score.
type WorkResult struct {
	UserID            int64  `json:"user_id"`
	Name              string `json:"name"`
	Worker            bool   `json:"is_worker"`
	Open              int    `json:"open"`
	Overdue           int    `json:"overdue"`
	WaitingInput      int    `json:"waiting_input"`
	PendingReview     int    `json:"pending_review"`
	Accepted          int    `json:"accepted"`
	Returned          int    `json:"returned"`
	FirstReviewed     int    `json:"first_reviewed"`
	FirstPassed       int    `json:"first_passed"`
	OnTime            int    `json:"on_time"`
	Timed             int    `json:"timed"`
	MissingSubmission int    `json:"missing_submission"`
	SelfClosed        int    `json:"self_closed"`
	IndependentJobs   int    `json:"independent_jobs"`
}

// WorkResults only returns the viewer's own row unless the active human
// viewer is a superadmin. Scope the entire query, including requests from the
// directory, in the same database snapshot. Only an explicit review counts.
// A later pass cannot erase a rejection or create a new first review.
func (s *Store) WorkResults(ctx context.Context, viewerID int64, ids []int64, days int) ([]WorkResult, error) {
	if days < 1 || days > 90 || len(ids) > 100 {
		return nil, ErrConflict
	}
	rows, err := s.pool.Query(ctx, `WITH visible AS (
   SELECT u.id, u.name, u.is_worker FROM users u JOIN users viewer ON viewer.id=$1
   WHERE viewer.status='active' AND NOT viewer.is_worker
   AND (u.id=viewer.id OR viewer.is_superadmin) AND u.id=ANY($2::bigint[])
 ), recent AS (
   SELECT o.assignee_id,o.task_id,o.outcome, NOT EXISTS(SELECT 1 FROM task_outcomes prev
     WHERE prev.task_id=o.task_id AND prev.id<o.id) AS first_review
   FROM task_outcomes o JOIN visible v ON v.id=o.assignee_id
   WHERE o.created_at BETWEEN now()-$3::int * interval '24 hours' AND now()
 ), reviews AS (
   SELECT o.assignee_id, count(distinct o.task_id) FILTER (WHERE o.outcome='accepted') accepted,
     count(distinct o.task_id) FILTER (WHERE o.outcome='rejected') returned,
     count(*) FILTER (WHERE first_review) first_reviewed,
     count(*) FILTER (WHERE first_review AND o.outcome='accepted') first_passed,
     count(distinct t.id) FILTER (WHERE t.submitted_at<=t.deadline) on_time,
     count(distinct t.id) FILTER (WHERE t.submitted_at IS NOT NULL AND t.deadline IS NOT NULL) timed,
     count(distinct t.id) FILTER (WHERE t.submitted_at IS NULL AND t.deadline IS NOT NULL) missing
   FROM recent o LEFT JOIN tasks t ON t.id=o.task_id AND o.outcome='accepted'
     AND t.status='accepted' AND t.assignee_id=o.assignee_id
   GROUP BY o.assignee_id
 ), queue AS (
   SELECT assignee_id,count(*) FILTER(WHERE status NOT IN ('done','accepted')) open_count,
    count(*) FILTER(WHERE status NOT IN ('done','accepted') AND deadline<now()) overdue,
    count(*) FILTER(WHERE status='awaiting_input') waiting_input,
    count(*) FILTER(WHERE status='done') pending_review,
    count(*) FILTER(WHERE status='accepted') self_closed
   FROM tasks t JOIN visible v ON v.id=t.assignee_id
   WHERE status IN ('pending','in_progress','awaiting_input','done')
      OR (status='accepted' AND assigner_id=assignee_id
          AND submitted_at BETWEEN now()-$3::int * interval '24 hours' AND now()
          AND NOT EXISTS (SELECT 1 FROM task_outcomes o WHERE o.task_id=t.id AND o.outcome='accepted'))
   GROUP BY assignee_id
 )
 SELECT v.id,v.name,v.is_worker,COALESCE(q.open_count,0),COALESCE(q.overdue,0),
   COALESCE(q.waiting_input,0),COALESCE(q.pending_review,0),
   COALESCE(r.accepted,0),COALESCE(r.returned,0),COALESCE(r.first_reviewed,0),COALESCE(r.first_passed,0),
   COALESCE(r.on_time,0),COALESCE(r.timed,0),COALESCE(r.missing,0),COALESCE(q.self_closed,0),
   (SELECT count(*) FROM worker_runs w WHERE w.task_id IS NULL AND w.status='completed' AND w.outcome='succeeded'
     AND w.completed_at BETWEEN now()-$3::int * interval '24 hours' AND now()
     AND ((NOT v.is_worker AND w.requested_by=v.id) OR (v.is_worker AND w.worker_id=v.id)))
 FROM visible v LEFT JOIN queue q ON q.assignee_id=v.id LEFT JOIN reviews r ON r.assignee_id=v.id
 ORDER BY v.id`, viewerID, ids, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := make([]WorkResult, 0, len(ids))
	for rows.Next() {
		var r WorkResult
		if err := rows.Scan(&r.UserID, &r.Name, &r.Worker, &r.Open, &r.Overdue, &r.WaitingInput,
			&r.PendingReview, &r.Accepted, &r.Returned, &r.FirstReviewed, &r.FirstPassed,
			&r.OnTime, &r.Timed, &r.MissingSubmission, &r.SelfClosed, &r.IndependentJobs); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}
