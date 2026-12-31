package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Scope and Speaker are ordinal labels inside this snapshot. Group names,
// member IDs, message links, quoted text and task information are not needed.
type FollowupTitle struct {
	ID      int64
	Version string
	Hint    bool
	Kind    string
	Title   string
	At      time.Time
	Scope   int
	Speaker int
}

func (s *Store) PendingFollowupTitles(ctx context.Context, user int64, ids []int64, offset int) ([]FollowupTitle, error) {
	if user <= 0 || offset < 0 || offset > 1000000 || ids != nil && (len(ids) == 0 || len(ids) > MaxFollowupPage || offset != 0) {
		return nil, ErrFollowupUnavailable
	}
	rows, err := s.pool.Query(ctx, followupScopeSQL+`,
 selected AS (
   SELECT id,version,is_hint,kind,title,event_at,chat,project_id,actor_user_id
   FROM candidates WHERE review_id IS NULL AND ($2::bigint[] IS NULL OR id=ANY($2))
   ORDER BY event_at DESC,id DESC LIMIT $3 OFFSET $4
 )
 SELECT id,version,is_hint,kind,left(title,160),event_at,
   dense_rank() OVER(ORDER BY chat,project_id,kind),
   CASE WHEN actor_user_id IS NOT NULL THEN dense_rank() OVER(PARTITION BY chat,project_id,kind ORDER BY actor_user_id) ELSE 0 END
 FROM selected ORDER BY event_at DESC,id DESC`, user, ids, MaxFollowupPage, offset)
	if err != nil {
		return nil, err
	}
	result, err := pgx.CollectRows(rows, pgx.RowToStructByPos[FollowupTitle])
	if err == nil && ids != nil && len(result) != len(ids) {
		return nil, ErrFollowupUnavailable
	}
	return result, err
}
