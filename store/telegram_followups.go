package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Reviews belong to the monitor recipient. They are not a new task state.
type TelegramFollowup struct {
	Version        string     `json:"version"`
	Hint           bool       `json:"hint,omitempty"`
	ID             int64      `json:"id"`
	Kind           string     `json:"kind"`
	Group          string     `json:"group"`
	Title          string     `json:"title"`
	Content        string     `json:"content"`
	EventAt        time.Time  `json:"event_at"`
	SourceURL      string     `json:"source_url,omitempty"`
	ProjectID      *int64     `json:"project_id,omitempty"`
	ReviewID       *int64     `json:"review_id,omitempty"`
	Outcome        string     `json:"outcome,omitempty"`
	ReviewedAt     *time.Time `json:"reviewed_at,omitempty"`
	TaskID         *int64     `json:"task_id,omitempty"`
	TaskTitle      string     `json:"task_title,omitempty"`
	TaskStatus     string     `json:"task_status,omitempty"`
	Assignee       string     `json:"assignee,omitempty"`
	Deadline       *time.Time `json:"deadline,omitempty"`
	SuggestedID    *int64     `json:"suggested_id,omitempty"`
	SuggestedTitle string     `json:"suggested_title,omitempty"`
}

type TelegramFollowupPage struct {
	Hints   int                `json:"hints"` // Subset of Pending without an explicit follow_up decision.
	Enabled bool               `json:"enabled"`
	Pending int                `json:"pending"`
	Handled int                `json:"handled"`
	Items   []TelegramFollowup `json:"items"`
}

var ErrFollowupUnavailable = errors.New("群聊跟进已处理、权限或项目发生变化，请刷新后核对")

// Re-evaluate both the monitor and the delegation graph on every read and
// write. Monitoring is independent of listening and the daily digest. Even
// a superadmin cannot inherit another person's historical observations.
const followupScopeSQL = `WITH RECURSIVE ` + effectiveActiveGrantsCTE + `,
settings AS MATERIALIZED (
 SELECT key, nullif(value,'')::jsonb AS config FROM kv_state
 WHERE starts_with(key, 'telegram.group_monitor:') OR starts_with(key, 'telegram.group:')
), recipients AS MATERIALIZED (
 SELECT m.config->>'chat_id' AS chat, u.is_superadmin,
        coalesce(nullif(g.config->>'title',''),nullif(m.config->>'group_title',''),'未命名群') AS title
 FROM settings m
 JOIN users u ON u.id=$1 AND u.status='active' AND NOT u.is_worker
 JOIN settings g ON g.key='telegram.group:' || (m.config->>'chat_id')
 WHERE m.key='telegram.group_monitor:' || (m.config->>'chat_id') AND g.config->'chat_id'=m.config->'chat_id'
 AND m.config @> '{"enabled":true}' AND m.config->>'notify_user_id'=u.id::text
 AND g.config->>'status' IN ('member','administrator','creator','owner','restricted')
 AND (u.is_superadmin OR EXISTS (
     SELECT 1 FROM effective_active a WHERE a.user_id=u.id AND a.action='manage_telegram_group'
     AND a.target IN ('_all','telegram:group:' || (m.config->>'chat_id'))))
), candidates AS NOT MATERIALIZED (
 SELECT e.id,e.event_at,e.kind,e.title,e.content,e.source_message_id,e.metadata,e.actor_user_id,
        NOT (e.metadata ? 'follow_up') AS is_hint,
        (extract(epoch FROM e.updated_at)*1000000)::bigint::text || ':' ||
          coalesce(e.project_id,gp.project_id,0)::text AS version,
        coalesce(e.project_id,gp.project_id) AS project_id,
        g.chat,g.title AS group_title,g.is_superadmin,
        r.id AS review_id,r.reviewed_at,r.outcome,r.task_id
 FROM work_evidence e
 JOIN recipients g ON g.chat=e.metadata->>'telegram_chat_id'
 JOIN chat_messages cm ON cm.id=e.source_message_id
 JOIN chat_sessions cs ON cs.id=cm.session_id AND cs.channel='telegram:group:' || g.chat
 LEFT JOIN telegram_group_projects gp ON gp.chat_id=g.chat::bigint
 LEFT JOIN telegram_followup_reviews r ON r.evidence_id=e.id AND r.user_id=$1
 WHERE e.created_by=$1 AND e.source_type='telegram_group_analysis' AND e.status='observed'
   AND e.task_id IS NULL AND (e.kind='risk' OR e.metadata @> '{"follow_up":true}')
   AND (e.metadata @> '{"follow_up":true}' OR
        (e.kind='risk' AND NOT e.metadata ? 'follow_up'
         AND (e.event_at >= now()-interval '30 days' OR r.id IS NOT NULL OR EXISTS (
           SELECT 1 FROM day_reminders d WHERE d.user_id=$1 AND d.kind='followup' AND d.source_id=e.id
           AND d.version=(extract(epoch FROM e.event_at)*1000000)::bigint AND d.remind_at>now()-interval '1 day'))))
)`

// Same visibility as TaskAccessForUser. A private link never expands access.
const followupTaskVisibleSQL = `(c.is_superadmin OR $1 IN (t.assigner_id,t.assignee_id)
 OR EXISTS (SELECT 1 FROM task_participants p WHERE p.task_id=t.id AND p.user_id=$1))`

// A task number is only a hint. Look at the cited messages (never model
// text), discard ambiguous references, then check visibility and project.
// Keep the regex and task lookup out of the board's count-only path.
const followupHintSQL = `
 LEFT JOIN LATERAL (
   SELECT t.id, t.title FROM tasks t
   WHERE c.id IS NOT NULL AND c.review_id IS NULL
     AND t.id = (
       SELECT min(m[1])::bigint FROM jsonb_array_elements_text(
         CASE WHEN jsonb_typeof(c.metadata->'source_message_ids')='array'
              THEN c.metadata->'source_message_ids' ELSE jsonb_build_array(c.source_message_id) END
       ) AS ref(id)
       JOIN chat_messages src ON src.id = CASE WHEN ref.id ~ '^[0-9]{1,18}$' THEN ref.id::bigint END
         AND src.provider='telegram' AND src.external_chat_ref=c.chat AND src.role='user'
       JOIN chat_sessions sess ON sess.id=src.session_id AND sess.channel='telegram:group:' || c.chat
       CROSS JOIN LATERAL regexp_matches(src.content,
         '(?:任务[[:space:]]*(?:内部编号|编号|ID)[[:space:]:：]*|[#＃])[[:space:]]*([1-9][0-9]{0,17})(?![0-9A-Za-z_])','gi') m
       HAVING count(DISTINCT m[1])=1
     )
     AND (c.project_id IS NULL OR c.project_id=t.project_id)
     AND t.status IN ('pending','in_progress','awaiting_input','done') AND ` + followupTaskVisibleSQL + `
 ) AS hint ON true`

// TelegramFollowups returns counts and one page from the same snapshot.
// Resolve task details only for the displayed rows. Limit zero returns
// counts only so opening the task board never preloads group text.
func (s *Store) TelegramFollowups(ctx context.Context, userID int64, handled bool, limit, offset int) (TelegramFollowupPage, error) {
	return s.TelegramFollowupsAt(ctx, userID, handled, limit, offset, 0)
}

// TelegramFollowupsAt pins a requested source inside the same authorised page.
// It never adds an item or changes the pending/handled counts.
func (s *Store) TelegramFollowupsAt(ctx context.Context, userID int64, handled bool, limit, offset int, focus int64) (TelegramFollowupPage, error) {
	page := TelegramFollowupPage{Items: []TelegramFollowup{}}
	rows, err := s.pool.Query(ctx, followupScopeSQL+`,
 queue AS MATERIALIZED (SELECT id,event_at,reviewed_at,is_hint FROM candidates),
 counts AS (SELECT EXISTS(SELECT FROM recipients),count(*) FILTER (WHERE reviewed_at IS NULL),
          count(reviewed_at),count(*) FILTER(WHERE reviewed_at IS NULL AND is_hint) FROM queue),
 shown AS (SELECT id FROM queue WHERE (reviewed_at IS NOT NULL)=$2
           ORDER BY (id=$5) DESC,reviewed_at DESC,event_at DESC,id DESC LIMIT $3 OFFSET $4)
 SELECT counts.*, c.id,coalesce(c.version,''),coalesce(c.is_hint,false),coalesce(c.kind,''),coalesce(c.group_title,''),coalesce(c.title,''),coalesce(c.content,''),
        c.event_at,c.project_id,c.review_id,coalesce(c.outcome,''),c.reviewed_at,
        t.id,coalesce(t.title,''),coalesce(t.status,''),coalesce(u.name,''),t.deadline,
        coalesce(cm.external_chat_ref,''),coalesce(cm.external_message_ref,''),hint.id,coalesce(hint.title,'')
 FROM counts LEFT JOIN shown ON true LEFT JOIN candidates c ON c.id=shown.id
 LEFT JOIN tasks t ON t.id=c.task_id AND `+followupTaskVisibleSQL+`
 LEFT JOIN users u ON u.id=t.assignee_id
 LEFT JOIN chat_messages cm ON cm.id=c.source_message_id AND cm.provider='telegram' AND cm.external_chat_ref=c.chat`+followupHintSQL+`
 ORDER BY (c.id=$5) DESC,c.reviewed_at DESC,c.event_at DESC,c.id DESC`, userID, handled, min(max(limit, 0), MaxFollowupPage), max(offset, 0), focus)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var f TelegramFollowup
		var id *int64
		var event *time.Time
		var chat, msg string
		if err := rows.Scan(&page.Enabled, &page.Pending, &page.Handled, &page.Hints, &id, &f.Version, &f.Hint, &f.Kind, &f.Group, &f.Title,
			&f.Content, &event, &f.ProjectID, &f.ReviewID, &f.Outcome, &f.ReviewedAt, &f.TaskID, &f.TaskTitle, &f.TaskStatus,
			&f.Assignee, &f.Deadline, &chat, &msg, &f.SuggestedID, &f.SuggestedTitle); err != nil {
			return page, err
		}
		if id != nil {
			f.ID, f.EventAt = *id, *event
			f.SourceURL = telegramSourceURL(chat, msg)
			page.Items = append(page.Items, f)
		}
	}
	return page, rows.Err()
}

// https://core.telegram.org/api/links#message-links
// Basic groups and albums without a numeric message reference have no link.
func telegramSourceURL(chat, msg string) string {
	dialogID, err := strconv.ParseInt(chat, 10, 64)
	if err != nil || dialogID >= -1000000000000 {
		return ""
	}
	messageID, err := strconv.ParseInt(msg, 10, 32)
	if err != nil || messageID <= 0 {
		return ""
	}
	return fmt.Sprintf("https://t.me/c/%d/%d", -(dialogID + 1000000000000), messageID)
}

type followupDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Claim before creating a task. The unique review makes two competing
// confirmations (even with different edits) mutually exclusive. A failed
// assignment rolls the claim back with all task and worker changes.
func claimFollowup(ctx context.Context, db followupDB, userID, evidenceID, projectID int64, review TelegramFollowupReview) error {
	return claimFollowups(ctx, db, userID, []int64{evidenceID}, []string{""}, projectID, review)
}

// One visibility snapshot for the entire selection. Lock competing review
// keys in ID order, regardless of the order in which people selected rows.
func claimFollowups(ctx context.Context, db followupDB, userID int64, ids []int64, versions []string, projectID int64, review TelegramFollowupReview) error {
	tag, err := db.Exec(ctx, followupScopeSQL+`
 INSERT INTO telegram_followup_reviews(evidence_id,user_id,task_id,outcome)
 SELECT c.id,$1,NULLIF($3::bigint,0),$5 FROM candidates c
 JOIN unnest($2::bigint[],$6::text[]) selected(id,version) ON selected.id=c.id
 WHERE c.review_id IS NULL AND (selected.version='' OR selected.version=c.version)
 AND ($4::bigint=0 OR c.project_id IS NULL OR c.project_id=$4)
 AND ($3::bigint=0 OR EXISTS (
   SELECT 1 FROM tasks t WHERE t.id=$3 AND (c.project_id IS NULL OR c.project_id=t.project_id)
   AND t.status IN ('pending','in_progress','awaiting_input','done') AND `+followupTaskVisibleSQL+`))
 ORDER BY c.id
 ON CONFLICT (evidence_id,user_id) DO NOTHING`, userID, ids, review.TaskID, projectID, review.Action, versions)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return ErrFollowupUnavailable
	}
	return nil
}

const MaxFollowupPage = 50

type FollowupRef struct {
	ID      int64  `json:"id"`
	Version string `json:"version"`
}

type FollowupBatch struct {
	TelegramFollowupReview
	Items []FollowupRef `json:"items"`
}

func (b FollowupBatch) Valid() bool {
	if !b.TelegramFollowupReview.Valid() || b.Action == "restore" || len(b.Items) == 0 || len(b.Items) > MaxFollowupPage {
		return false
	}
	seen := map[int64]bool{}
	for _, v := range b.Items {
		if v.ID <= 0 || seen[v.ID] || v.Version == "" || len(v.Version) > 64 {
			return false
		}
		seen[v.ID] = true
	}
	return true
}

// A stale version, revoked grant, incompatible project or a concurrent
// confirmation must leave ALL other items untouched. Restores remain bound
// to an individual receipt, including after a multi-item confirmation.
func (s *Store) ReviewFollowupBatch(ctx context.Context, userID int64, b FollowupBatch) error {
	if userID <= 0 || !b.Valid() {
		return ErrFollowupUnavailable
	}
	ids, versions := make([]int64, len(b.Items)), make([]string, len(b.Items))
	for i, v := range b.Items {
		ids[i], versions[i] = v.ID, v.Version
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := claimFollowups(ctx, tx, userID, ids, versions, 0, b.TelegramFollowupReview); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type TelegramFollowupReview struct {
	Action   string `json:"action"`
	TaskID   int64  `json:"task_id"`
	ReviewID int64  `json:"review_id"`
}

func (r TelegramFollowupReview) Valid() bool {
	switch r.Action {
	case "ignore", "handled":
		return r.TaskID == 0 && r.ReviewID == 0
	case "link":
		return r.TaskID > 0 && r.ReviewID == 0
	case "restore":
		return r.TaskID == 0 && r.ReviewID > 0
	default:
		return false
	}
}

// Restoring requires the exact receipt, so an old browser tab cannot
// accidentally reverse a newer decision. It never changes the task.
func (s *Store) ReviewTelegramFollowup(ctx context.Context, userID, evidenceID int64, review TelegramFollowupReview) error {
	if userID < 1 || evidenceID < 1 || !review.Valid() {
		return ErrFollowupUnavailable
	}
	if review.Action != "restore" {
		return claimFollowup(ctx, s.pool, userID, evidenceID, 0, review)
	}
	tag, err := s.pool.Exec(ctx, followupScopeSQL+`
 DELETE FROM telegram_followup_reviews r USING candidates c
 WHERE c.id=$2 AND c.review_id=$3 AND r.id=c.review_id`, userID, evidenceID, review.ReviewID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFollowupUnavailable
	}
	return nil
}
