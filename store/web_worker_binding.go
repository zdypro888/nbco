package store

import (
	"context"
	"time"
)

// Web bindings use the existing short-lived recovery value for direct handoff
// to the issuing human. Only the trusted Web channel assigns this namespace.
// Redemption, rotation, revocation and expiry all invalidate the same row.
const WebWorkerBindingPrefix = "web-worker:"

// Recheck the effective grant and ownership in the same snapshot as the code.
// Even a superadmin may only pick up a code that they issued themselves.
const managedWorkers = `
 FROM users w
 JOIN users viewer ON viewer.id=$1 AND viewer.status='active' AND NOT viewer.is_worker
 WHERE w.is_worker AND w.status='active'
   AND (viewer.is_superadmin OR (w.owner_id = viewer.id AND EXISTS (
       SELECT FROM effective_active g
       WHERE g.user_id = viewer.id AND g.action = 'manage_worker' AND g.target = '_all'
   )))`

const webBindingScope = `
 b.created_by=$1 AND b.request_key LIKE '` + WebWorkerBindingPrefix + `%'
   AND b.recovery_code <> '' AND b.expires_at > now()`

// WorkerBindingState separates the current credential from a pending Web code.
// A replacement can be issued while the original client is still bound.
type WorkerBindingState struct {
	Bound     bool
	ExpiresAt *time.Time
}

// WorkerBindingStates returns metadata only. Missing rows mean the viewer
// cannot manage that worker, not that the worker has no binding.
func (s *Store) WorkerBindingStates(ctx context.Context, userID int64) (map[int64]WorkerBindingState, error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`,
		managed AS (SELECT w.id`+managedWorkers+`)
		SELECT m.id, EXISTS (SELECT FROM api_tokens t WHERE t.user_id=m.id), b.expires_at
		FROM managed m LEFT JOIN worker_bind_codes b ON b.worker_id=m.id
		  AND `+webBindingScope, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]WorkerBindingState)
	for rows.Next() {
		var workerID int64
		var state WorkerBindingState
		if err := rows.Scan(&workerID, &state.Bound, &state.ExpiresAt); err != nil {
			return nil, err
		}
		out[workerID] = state
	}
	return out, rows.Err()
}

func (s *Store) WebWorkerBindCode(ctx context.Context, userID, workerID int64) (string, time.Time, error) {
	var code string
	var expires time.Time
	err := s.pool.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
		SELECT b.recovery_code, b.expires_at FROM worker_bind_codes b
		WHERE b.worker_id=$2 AND `+webBindingScope+`
		AND b.worker_id IN (SELECT w.id`+managedWorkers+`)`,
		userID, workerID).Scan(&code, &expires)
	return code, expires, wrapErr(err)
}
