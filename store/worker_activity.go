package store

import (
	"context"
	"time"
)

// WorkerActivity is an admin snapshot. Claimed includes leases awaiting
// delivery. The last central call may be the reviewer, never infer a local
// CLI's execution model from it.
type WorkerActivity struct {
	Queued        int        `json:"queued"`
	Paused        int        `json:"paused"`
	Claimed       int        `json:"claimed"`
	Retrying      int        `json:"retrying"`
	AwaitingInput int        `json:"awaiting_input"`
	LastModel     string     `json:"last_model,omitempty"`
	LastUsageAt   *time.Time `json:"last_usage_at,omitempty"`
}

// WorkerActivities reads all visible workers together, without applying the
// pagination limit of the separate run browser or returning task contents.
func (s *Store) WorkerActivities(ctx context.Context, ids []int64) (map[int64]WorkerActivity, error) {
	out := make(map[int64]WorkerActivity, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		WITH queue AS (
			SELECT worker_id, count(*) FILTER (WHERE status='queued' AND dispatch_paused_at IS NULL) AS queued,
				count(*) FILTER (WHERE status IN ('queued','retry_wait') AND dispatch_paused_at IS NOT NULL) AS paused,
				count(*) FILTER (WHERE status='claimed') AS claimed,
				count(*) FILTER (WHERE status='retry_wait' AND dispatch_paused_at IS NULL) AS retrying,
				count(*) FILTER (WHERE status='awaiting_input') AS awaiting
			FROM worker_runs
			WHERE worker_id=ANY($1::bigint[]) AND status IN ('queued','claimed','retry_wait','awaiting_input')
			GROUP BY worker_id
		), recent AS (
			SELECT DISTINCT ON (user_id) user_id,model,created_at
			FROM ai_usage WHERE user_id=ANY($1::bigint[]) AND kind='worker_llm'
				AND created_at >= now()-interval '30 days'
			ORDER BY user_id,created_at DESC,id DESC
		)
		SELECT w.id, coalesce(q.queued,0), coalesce(q.paused,0), coalesce(q.claimed,0), coalesce(q.retrying,0), coalesce(q.awaiting,0),
			coalesce(r.model,''),r.created_at
		FROM unnest($1::bigint[]) AS w(id)
		LEFT JOIN queue q ON q.worker_id=w.id LEFT JOIN recent r ON r.user_id=w.id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var a WorkerActivity
		if err := rows.Scan(&id, &a.Queued, &a.Paused, &a.Claimed, &a.Retrying, &a.AwaitingInput, &a.LastModel, &a.LastUsageAt); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}
