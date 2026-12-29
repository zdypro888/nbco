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
const webBindingScope = `
 FROM worker_bind_codes b
 JOIN users viewer ON viewer.id = b.created_by AND viewer.status = 'active' AND NOT viewer.is_worker
 JOIN users w ON w.id = b.worker_id AND w.is_worker AND w.status = 'active'
 WHERE b.created_by = $1 AND b.request_key LIKE '` + WebWorkerBindingPrefix + `%'
   AND b.recovery_code <> '' AND b.expires_at > now()
   AND (viewer.is_superadmin OR (w.owner_id = viewer.id AND EXISTS (
       SELECT FROM effective_active g
       WHERE g.user_id = viewer.id AND g.action = 'manage_worker' AND g.target = '_all'
   )))`

// WebWorkerBindings only returns availability. Lists never fetch binding values.
func (s *Store) WebWorkerBindings(ctx context.Context, userID int64) (map[int64]time.Time, error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
		SELECT b.worker_id, b.expires_at`+webBindingScope, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]time.Time)
	for rows.Next() {
		var workerID int64
		var expires time.Time
		if err := rows.Scan(&workerID, &expires); err != nil {
			return nil, err
		}
		out[workerID] = expires
	}
	return out, rows.Err()
}

func (s *Store) WebWorkerBindCode(ctx context.Context, userID, workerID int64) (string, time.Time, error) {
	var code string
	var expires time.Time
	err := s.pool.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
		SELECT b.recovery_code, b.expires_at`+webBindingScope+` AND b.worker_id=$2`,
		userID, workerID).Scan(&code, &expires)
	return code, expires, wrapErr(err)
}
