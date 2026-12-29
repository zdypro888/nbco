package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ConversationExcerpt contains no tool arguments, result actions, reasoning,
// approval handles, session summaries or engine state.
type ConversationExcerpt struct {
	ID        int64     `json:"id"`
	SessionID int64     `json:"session_id"`
	Question  string    `json:"question"`
	Answer    string    `json:"answer"`
	At        time.Time `json:"at"`
}

// PendingTurnPreview is only for constructing read-only operation summaries.
// Arguments, hashes, checkpoints and decision material are never JSON history.
type PendingTurnPreview struct {
	ID        int64
	TurnID    int64
	Question  string
	Tools     []ConversationApprovalTool `json:"-"`
	Decisions map[string]bool            `json:"-"`
	ExpiresAt time.Time
}

type ConversationHistory struct {
	Pending   *PendingTurnPreview   `json:"-"`
	SessionID int64                 `json:"session_id"`
	Through   int64                 `json:"through"`
	Items     []ConversationExcerpt `json:"items"`
	Next      int64                 `json:"next_before,omitempty"`
}

// ConversationHistoryPage reads the active topic and its visible history at a
// single snapshot. Both sides of a turn must belong to this user's channel.
func (s *Store) ConversationHistoryPage(ctx context.Context, userID int64, channel string, before int64) (*ConversationHistory, error) {
	const pageSize = 16
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out := &ConversationHistory{Items: make([]ConversationExcerpt, 0, pageSize)}
	err = tx.QueryRow(ctx, `SELECT s.id, COALESCE((SELECT max(t.id) FROM conversation_turns t
	   WHERE t.session_id=s.id AND t.user_id=$1 AND t.channel=$2),0)
	   FROM chat_sessions s WHERE s.user_id=$1 AND s.channel=$2 AND s.active`, userID, channel).
		Scan(&out.SessionID, &out.Through)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// Bound the page before touching the browser. The SDK caps the entire
	// initial message snapshot at 512 KiB, even for multibyte content.
	rows, err := tx.Query(ctx, `SELECT t.id, t.session_id, left(q.content,4097), left(a.content,8193), t.started_at
	    FROM conversation_turns t
	    JOIN chat_sessions s ON s.id=t.session_id AND s.user_id=t.user_id AND s.channel=t.channel
	    JOIN chat_messages q ON q.id=t.user_message_id AND q.session_id=s.id AND q.role='user' AND q.context_eligible
	    JOIN chat_messages a ON a.id=t.assistant_message_id AND a.session_id=s.id AND a.role='assistant' AND a.context_eligible
	   WHERE t.user_id=$1 AND t.channel=$2 AND t.status='completed'
	     AND t.id<COALESCE(NULLIF($3::bigint,0),9223372036854775807)
	   ORDER BY t.id DESC LIMIT $4`, userID, channel, before, pageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Items) == pageSize {
			out.Next = out.Items[pageSize-1].ID
			break
		}
		var item ConversationExcerpt
		if err := rows.Scan(&item.ID, &item.SessionID, &item.Question, &item.Answer, &item.At); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The browser lazily connects on its first send. Include the current
	// unfinished question and public operation previews alongside completed
	// pairs, without charging for a model request or deciding anything.
	if before == 0 && out.SessionID != 0 {
		var p PendingTurnPreview
		err = tx.QueryRow(ctx, `SELECT a.id,t.id,left(q.content,2049),a.tools,a.decisions,a.expires_at
		  FROM conversation_turns t
		  JOIN chat_messages q ON q.id=t.user_message_id AND q.session_id=t.session_id AND q.role='user' AND q.context_eligible
		  JOIN conversation_approvals a ON a.turn_id=t.id
		 WHERE t.user_id=$1 AND t.channel=$2 AND t.session_id=$3 AND t.status='awaiting_approval'
		   AND a.status='pending' AND a.expires_at>now()
		 ORDER BY a.id LIMIT 1`, userID, channel, out.SessionID).
			Scan(&p.ID, &p.TurnID, &p.Question, &p.Tools, &p.Decisions, &p.ExpiresAt)
		if err == nil {
			out.Pending = &p
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// StartNextTopic closes only the topic the caller saw. A concurrent insertion
// locks the parent row via the foreign key. Re-check the latest turn after
// taking the lock so a stale tab can never discard a new conversation.
func (s *Store) StartNextTopic(ctx context.Context, userID int64, channel string, sessionID, through int64) (int64, error) {
	if userID <= 0 || sessionID <= 0 || through <= 0 || IsGroupChannel(channel) {
		return 0, ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var engine string
	if err := tx.QueryRow(ctx, `SELECT engine FROM chat_sessions
	    WHERE id=$1 AND user_id=$2 AND channel=$3 AND active FOR UPDATE`, sessionID, userID, channel).Scan(&engine); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrConflict
		}
		return 0, err
	}
	var latest int64
	var busy bool
	err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT max(id) FROM conversation_turns WHERE session_id=$1),0),
	    EXISTS(SELECT 1 FROM conversation_turns t WHERE t.session_id=$1 AND
	        (t.status='running' OR (t.status='awaiting_approval' AND NOT EXISTS (
	             SELECT 1 FROM conversation_approvals a WHERE a.turn_id=t.id AND a.status='pending' AND a.expires_at<=now()
	        ))))`, sessionID).Scan(&latest, &busy)
	if err != nil {
		return 0, err
	}
	if busy {
		return 0, ErrTurnInProgress
	}
	if latest != through {
		return 0, ErrConflict
	}
	if _, err = tx.Exec(ctx, `UPDATE chat_sessions SET active=FALSE,updated_at=now() WHERE id=$1`, sessionID); err != nil {
		return 0, err
	}
	var id int64
	if err = tx.QueryRow(ctx, `INSERT INTO chat_sessions(user_id,channel,engine) VALUES ($1,$2,$3) RETURNING id`, userID, channel, engine).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}
