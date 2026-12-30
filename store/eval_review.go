package store

import (
	"context"
	"time"

	"github.com/zdypro888/nbco/evalspec"
)

// Content is immutable. Edits are new drafts, so previous scores always
// identify the inputs and assertions that were actually tested.
func (s *Store) ReviewEvalCase(ctx context.Context, actor, id int64, seen time.Time, enable bool) error {
	if enable {
		c, err := s.ConversationEvalCaseByID(ctx, id)
		if err != nil {
			return err
		}
		if _, _, err = evalspec.Parse(c.Channel, c.UserInput, c.Assertions); err != nil {
			return err
		}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE conversation_eval_cases c SET enabled=$3,reviewed_by=$1,reviewed_at=now(),updated_at=now()
 FROM users u WHERE u.id=$1 AND u.status='active' AND u.is_superadmin AND NOT u.is_worker
 AND c.id=$2 AND c.updated_at=$4 AND c.enabled<>$3`, actor, id, enable, seen)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

type EvalSeed struct {
	ID      int64     `json:"id"`
	Channel string    `json:"channel"`
	Outcome string    `json:"outcome"`
	Tools   []string  `json:"expected_tools"`
	At      time.Time `json:"at"`
}

// Only coarse outcomes and static tool names may seed a failure template.
// Never load excerpts, parameters, evidence, personal identifiers or chat IDs.
func (s *Store) EvalSeeds(ctx context.Context, actor int64) ([]EvalSeed, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id,CASE WHEN a.channel LIKE 'telegram:group:%' THEN 'telegram:group:eval'
    WHEN a.channel='telegram' THEN 'telegram' ELSE 'api' END,a.outcome,a.expected_tools,a.created_at
 FROM action_turns a JOIN users u ON u.id=$1 AND u.status='active' AND u.is_superadmin AND NOT u.is_worker
 WHERE a.outcome IN ('no_result','tool_handler_error') OR (a.requires_action AND a.outcome='answered_without_tool')
 ORDER BY a.id DESC LIMIT 12`, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalSeed{}
	for rows.Next() {
		var item EvalSeed
		if err = rows.Scan(&item.ID, &item.Channel, &item.Outcome, &item.Tools, &item.At); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
