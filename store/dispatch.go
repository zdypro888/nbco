package store

import "context"

// DispatchStats describes a worker at the start of a planning request.
// Open counts business tasks, not execution attempts. Reviews are counted
// separately so repeated submissions cannot multiply the number of tasks.
type DispatchStats struct {
	Open, Accepted int64
	Outcomes       map[string]TaskOutcomeStats
}

// WorkerDispatchStats reads the whole candidate pool in one statement and
// one PostgreSQL snapshot. Absent workers have zero history and zero load.
func (s *Store) WorkerDispatchStats(ctx context.Context, ids []int64) (map[int64]DispatchStats, error) {
	stats := make(map[int64]DispatchStats, len(ids))
	if len(ids) == 0 {
		return stats, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT assignee_id, '' AS kind,
		       count(*) FILTER (WHERE status IN ('pending','in_progress','awaiting_input')),
		       count(*) FILTER (WHERE status='accepted')
		FROM tasks WHERE assignee_id=ANY($1::bigint[]) GROUP BY assignee_id
		UNION ALL
		SELECT assignee_id, task_kind,
		       count(*) FILTER (WHERE outcome='rejected'),
		       count(*) FILTER (WHERE outcome='accepted')
		FROM task_outcomes WHERE assignee_id=ANY($1::bigint[]) GROUP BY assignee_id, task_kind`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, openOrRejected, accepted int64
		var kind string
		if err := rows.Scan(&id, &kind, &openOrRejected, &accepted); err != nil {
			return nil, err
		}
		st := stats[id]
		if kind == "" {
			st.Open, st.Accepted = openOrRejected, accepted
		} else {
			if st.Outcomes == nil {
				st.Outcomes = make(map[string]TaskOutcomeStats)
			}
			st.Outcomes[kind] = TaskOutcomeStats{Accepted: accepted, Rejected: openOrRejected}
		}
		stats[id] = st
	}
	return stats, rows.Err()
}

// ActiveAssignees fetches the names and wake-up flags needed by a whole plan.
// Unknown and inactive IDs are absent. The writer rechecks under transaction locks.
func (s *Store) ActiveAssignees(ctx context.Context, ids []int64) (map[int64]*User, error) {
	out := make(map[int64]*User, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, is_worker FROM users WHERE id = ANY($1) AND status='active'`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		u := &User{Status: UserActive}
		if err := rows.Scan(&u.ID, &u.Name, &u.IsWorker); err != nil {
			return nil, err
		}
		out[u.ID] = u
	}
	return out, rows.Err()
}
