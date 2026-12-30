package store

import (
	"context"
)

type ConnectionState struct {
	Enabled    bool
	Definition string
	Revision   int64
}

func (s *Store) ConnectionStates(ctx context.Context, actor int64) (map[string]ConnectionState, error) {
	rows, err := s.pool.Query(ctx, `SELECT service,enabled,definition,revision FROM connection_access WHERE user_id=$1`, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ConnectionState{}
	for rows.Next() {
		var service string
		var v ConnectionState
		if err := rows.Scan(&service, &v.Enabled, &v.Definition, &v.Revision); err != nil {
			return nil, err
		}
		out[service] = v
	}
	return out, rows.Err()
}

// Revisions survive disconnects. A concurrent or stale page must not be able
// to reconnect a service after a later explicit withdrawal.
func (s *Store) DecideConnection(ctx context.Context, actor int64, service string, revision int64, enabled bool, definition string) error {
	if service == "" || revision < 0 || enabled && definition == "" {
		return ErrConflict
	}
	if !enabled {
		definition = ""
	}
	const live = `EXISTS (SELECT 1 FROM users WHERE id=$1 AND status='active' AND NOT is_worker)`
	var changed int64
	var err error
	if revision == 0 {
		err = s.pool.QueryRow(ctx, `INSERT INTO connection_access(user_id,service,enabled,definition)
            SELECT $1,$2,$3,$4 WHERE `+live+` ON CONFLICT DO NOTHING RETURNING revision`, actor, service, enabled, definition).Scan(&changed)
	} else {
		err = s.pool.QueryRow(ctx, `UPDATE connection_access SET enabled=$3,definition=$4,revision=revision+1,updated_at=now()
            WHERE user_id=$1 AND service=$2 AND revision=$5 AND `+live+` RETURNING revision`, actor, service, enabled, definition, revision).Scan(&changed)
	}
	if wrapErr(err) == ErrNotFound {
		return ErrConflict
	}
	return err
}
