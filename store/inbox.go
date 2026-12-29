package store

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Live tabs share a one-shot signal per user. Signals carry no data. The
// database remains authoritative across restarts and other app processes.
type inboxChanges struct {
	mu     sync.Mutex
	active map[int64]*inboxSignal
}

type inboxSignal struct {
	changed   chan struct{}
	listeners int
}

// WatchInbox must be called before reading the count to close the gap between
// the database snapshot and the wait. Always release when leaving the request.
func (s *Store) WatchInbox(userID int64) (<-chan struct{}, func()) {
	c := &s.inboxChanges
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		c.active = make(map[int64]*inboxSignal)
	}
	signal := c.active[userID]
	if signal == nil {
		signal = &inboxSignal{changed: make(chan struct{})}
		c.active[userID] = signal
	}
	signal.listeners++
	return signal.changed, sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		signal.listeners--
		if signal.listeners == 0 && c.active[userID] == signal {
			delete(c.active, userID)
		}
	})
}

func (s *Store) inboxWritten(userID int64) {
	c := &s.inboxChanges
	c.mu.Lock()
	defer c.mu.Unlock()
	if signal := c.active[userID]; signal != nil {
		delete(c.active, userID)
		close(signal.changed)
	}
}

// InboxDelivery holds only explicit message references. Text in an arbitrary
// message never grants access to the tasks or files mentioned in it.
type InboxDelivery struct {
	UserID, TaskID, FileID int64
	Text                   string
	EventAt                *time.Time
	ReviewRevision         int64
}

type InboxMessage struct {
	ID         int64      `json:"id"`
	Text       string     `json:"text"`
	TaskID     int64      `json:"task_id,omitempty"`
	FileName   string     `json:"file_name,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	Read       bool       `json:"read"`
	EventAt    *time.Time `json:"event_at,omitempty"`
	Superseded bool       `json:"superseded,omitempty"`
}

type InboxPage struct {
	Messages   []InboxMessage `json:"messages"`
	Unread     int            `json:"unread"`
	NextBefore int64          `json:"next_before,omitempty"`
}

// DeliverInbox commits the local message and its transport receipt together.
// A direct, unkeyed notification needs no receipt. Keyed notifications share
// the ledger with external transports, even if channel bindings later change.
func (s *Store) DeliverInbox(ctx context.Context, msg InboxDelivery, key, contentHash string) (*NotificationDelivery, bool, error) {
	key = strings.TrimSpace(key)
	if msg.UserID <= 0 || (msg.FileID <= 0 && strings.TrimSpace(msg.Text) == "") || (key == "") != (contentHash == "") {
		return nil, false, ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if key != "" {
		existing, created, err := beginNotificationDelivery(ctx, tx, key, msg.UserID, contentHash)
		if err != nil || !created {
			return existing, false, err
		}
	}
	// A worker has its own execution queue. Do not acknowledge an inbox
	// notification for a recipient without an active Web sign-in method.
	tag, err := tx.Exec(ctx, `INSERT INTO inbox_messages(user_id,body,task_id,file_id,event_at,review_revision)
		SELECT u.id,$2,(SELECT id FROM tasks WHERE id=$3),NULLIF($4::bigint,0),$5,NULLIF($6::bigint,0)
		FROM users u JOIN api_tokens a ON a.user_id=u.id
		WHERE u.id=$1 AND u.status='active' AND NOT u.is_worker`,
		msg.UserID, msg.Text, msg.TaskID, msg.FileID, msg.EventAt, msg.ReviewRevision)
	if err != nil {
		return nil, false, wrapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, false, ErrNotFound
	}
	delivery := &NotificationDelivery{Status: NotificationDeliveryDelivered, UserID: msg.UserID}
	if key != "" {
		delivery, err = scanNotificationDelivery(tx.QueryRow(ctx, `UPDATE notification_deliveries
			SET status='delivered',delivered_at=now(),updated_at=now()
			WHERE delivery_key=$1 AND status='started' RETURNING `+notificationDeliveryCols, key))
		if err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	s.inboxWritten(msg.UserID)
	return delivery, true, nil
}

func (s *Store) InboxUnread(ctx context.Context, userID int64) (int, error) {
	var unread int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM inbox_messages WHERE user_id=$1 AND read_at IS NULL`, userID).Scan(&unread)
	return unread, err
}

func (s *Store) InboxPage(ctx context.Context, userID, before int64) (*InboxPage, error) {
	const limit = 20
	page := &InboxPage{}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM inbox_messages WHERE user_id=$1 AND read_at IS NULL`, userID).Scan(&page.Unread); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT m.id,m.body,coalesce(t.id,0),
			CASE WHEN f.id IS NULL THEN '' ELSE coalesce(nullif(f.original_name,''),'附件') END,
			m.created_at,m.read_at IS NOT NULL,m.event_at,
			m.review_revision IS NOT NULL AND (t.id IS NULL OR t.status<>'done' OR t.revision<>m.review_revision
			  OR (t.assigner_id<>u.id AND NOT EXISTS (SELECT 1 FROM task_participants p
			    WHERE p.task_id=t.id AND p.user_id=u.id AND p.role='reviewer')))
			FROM inbox_messages m JOIN users u ON u.id=m.user_id
			LEFT JOIN files f ON f.id=m.file_id
			LEFT JOIN tasks t ON t.id=m.task_id AND (u.is_superadmin OR u.id IN (t.assigner_id,t.assignee_id)
				OR EXISTS (SELECT 1 FROM task_participants tp WHERE tp.task_id=t.id AND tp.user_id=u.id))
			WHERE m.user_id=$1 AND ($2::bigint=0 OR m.id<$2) ORDER BY m.id DESC LIMIT $3`, userID, before, limit+1)
		if err != nil {
			return err
		}
		page.Messages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[InboxMessage])
		if err != nil {
			return err
		}
		if len(page.Messages) > limit {
			page.Messages = page.Messages[:limit]
			page.NextBefore = page.Messages[limit-1].ID
		}
		return nil
	})
	return page, err
}

// MarkInboxRead affects just the IDs the user has seen. Messages arriving in
// another tab or while the page is open must stay unread.
func (s *Store) MarkInboxRead(ctx context.Context, userID int64, ids []int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE inbox_messages SET read_at=now()
		WHERE user_id=$1 AND read_at IS NULL AND id=ANY($2)`, userID, ids)
	if err == nil && tag.RowsAffected() > 0 {
		s.inboxWritten(userID)
	}
	return err
}

func (s *Store) InboxFileID(ctx context.Context, userID, messageID int64) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT file_id FROM inbox_messages
		WHERE id=$1 AND user_id=$2 AND file_id IS NOT NULL`, messageID, userID).Scan(&id)
	return id, wrapErr(err)
}
