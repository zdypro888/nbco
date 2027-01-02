package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskReviewEventKey identifies a submission, including resubmissions with
// identical notification text. The delivery ledger also scopes it by recipient.
func TaskReviewEventKey(id, revision int64) string {
	return fmt.Sprintf("task:%d:review:%d", id, revision)
}

// WorkerCompletionEventKey stays identical across retries and upgrades.
func WorkerCompletionEventKey(runID int64, finalizationID string) string {
	return fmt.Sprintf("worker-run:%d:finalization:%s:completed", runID, finalizationID)
}

// ReviewTarget is resolved only from a typed occurrence or the original
// worker finalization. A description, including any AI rewrite, is never a link.
type ReviewTarget struct {
	TaskID   int64
	Revision int64
}

func (e *Event) reviewTarget() ReviewTarget {
	var id, revision int64
	if _, err := fmt.Sscanf(e.SourceKey, "task:%d:review:%d", &id, &revision); err == nil && id > 0 && revision > 0 && e.SourceKey == TaskReviewEventKey(id, revision) {
		return ReviewTarget{id, revision}
	}
	return ReviewTarget{}
}

func (e *Event) ReviewTaskID() int64 {
	return e.reviewTarget().TaskID
}

// SubmittedTask identifies the immutable submission, even after a review,
// reassignment or new execution. completeWorkerRun advances the claimed revision
// once. A manual review always advances it again.
func (r *WorkerRun) SubmittedTask() ReviewTarget {
	if r.TaskID == nil || r.TaskRevision == nil {
		return ReviewTarget{}
	}
	return ReviewTarget{*r.TaskID, *r.TaskRevision + 1}
}

func (s *Store) EventReviewTarget(ctx context.Context, e *Event) (ReviewTarget, error) {
	if target := e.reviewTarget(); target.TaskID > 0 {
		return target, nil
	}
	source, ok := strings.CutPrefix(e.SourceKey, "worker-run:")
	if !ok {
		return ReviewTarget{}, nil
	}
	id, tail, ok := strings.Cut(source, ":finalization:")
	runID, err := strconv.ParseInt(id, 10, 64)
	finalization, completed := strings.CutSuffix(tail, ":completed")
	if !ok || err != nil || runID <= 0 || !completed || finalization == "" || e.SourceKey != WorkerCompletionEventKey(runID, finalization) {
		return ReviewTarget{}, nil
	}

	// A direct run has no task. Only automatic acceptance can produce
	// 'accepted' at the exact submission revision. For later revisions keep
	// the original target so delivery rechecks and discards stale reminders.
	var run WorkerRun
	var current int64
	var status string
	err = s.pool.QueryRow(ctx, `SELECT r.task_id,r.task_revision,coalesce(t.revision,0),coalesce(t.status,'')
        FROM worker_runs r JOIN worker_run_attempts a ON a.run_id=r.id
        LEFT JOIN tasks t ON t.id=r.task_id
        WHERE r.id=$1 AND a.finalization_id=$2 AND a.finalization_kind=$3 AND a.status='completed'`,
		runID, finalization, workerFinalizationComplete).Scan(&run.TaskID, &run.TaskRevision, &current, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewTarget{}, ErrNotFound
	}
	if err != nil {
		return ReviewTarget{}, err
	}
	target := run.SubmittedTask()
	if current == target.Revision && status == TaskAccepted {
		return ReviewTarget{}, nil
	}
	return target, nil
}

func (s *Store) ReviewIsCurrent(ctx context.Context, target ReviewTarget, userID int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t
		WHERE t.id=$1 AND t.status='done' AND t.revision=$2
		  AND (t.assigner_id=$3 OR EXISTS (SELECT 1 FROM task_participants p
		    WHERE p.task_id=t.id AND p.user_id=$3 AND p.role='reviewer')))`,
		target.TaskID, target.Revision, userID).Scan(&ok)
	return ok, err
}

// 事件处理结果（events 表 outcome 字段取值）。
const (
	EventOutcomeHandled    = "handled"     // AI 产出通知并投递成功
	EventOutcomeSkipped    = "skipped"     // AI 判定不值得打扰，静默
	EventOutcomeFallback   = "fallback"    // AI 不可用/失败/空答复，降级原文推送
	EventOutcomeSuperseded = "superseded"  // 验收已处理、版本更新或验收人已变更
	EventOutcomeDropped    = "dropped"     // 决策人不可达（不存在/非活跃），事件丢弃
	EventOutcomeSendFailed = "send_failed" // AI 产出但通知投递失败

	// EventDeliveryModeGenerating is an internal durable boundary. Once set,
	// a reclaimed event must not rerun the AI turn because that turn may already
	// have consumed model resources before the process was interrupted. Event
	// turns are read-only, but replaying them could still generate duplicate or
	// inconsistent notifications.
	EventDeliveryModeGenerating = "generating"
)

// eventReplyMax 审计记录里 reply 摘要的最大字符数（rune）。
const (
	eventReplyMax    = 12000
	eventClaimLease  = 5 * time.Minute
	eventMaxAttempts = 6
)

type Event struct {
	ID                   int64
	SourceKey            string
	Kind                 string
	DeciderID            int64
	Detail               string
	NotificationRequired bool
	Outcome              string
	Reply                string
	Status               string
	Attempts             int
	AvailableAt          time.Time
	ClaimedAt            *time.Time
	DeliveryMode         string
	LastError            string
	CreatedAt            time.Time
	HandledAt            *time.Time
}

func scanEvent(row interface{ Scan(...any) error }) (*Event, error) {
	var e Event
	if err := row.Scan(&e.ID, &e.SourceKey, &e.Kind, &e.DeciderID, &e.Detail, &e.NotificationRequired, &e.Outcome, &e.Reply,
		&e.Status, &e.Attempts, &e.AvailableAt, &e.ClaimedAt, &e.DeliveryMode,
		&e.LastError, &e.CreatedAt, &e.HandledAt); err != nil {
		return nil, wrapErr(err)
	}
	return &e, nil
}

// RecordEvent 落一条系统事件处理记录（审计/可观测）。在事件处理完成后调用一次，
// outcome 见 EventOutcome* 常量。失败不阻断业务（调用方记日志）。
func (s *Store) RecordEvent(ctx context.Context, kind string, deciderID int64, detail, outcome, reply string) error {
	return s.execOne(ctx,
		`INSERT INTO events (kind, decider_id, detail, outcome, reply, status, handled_at)
		 VALUES ($1,$2,$3,$4,$5,'done',now())`,
		kind, deciderID, detail, outcome, truncateRunes(reply, eventReplyMax))
}

// EnqueueEvent 先持久化再返回。事务咨询锁把同一事件的五分钟去重变成跨实例原子操作。
func (s *Store) EnqueueEvent(ctx context.Context, kind string, deciderID int64, detail string, dedupeWindow time.Duration) (int64, bool, error) {
	return s.EnqueueEventWithPolicy(ctx, kind, deciderID, detail, false, dedupeWindow)
}

// EnqueueEventWithPolicy persists a domain event and records whether delivery
// is mandatory. A required duplicate upgrades an optional skipped event and
// reopens it, so changing a caller to the stronger policy cannot leave an old
// dedupe record silently suppressing the notification.
func (s *Store) EnqueueEventWithPolicy(ctx context.Context, kind string, deciderID int64, detail string, required bool, dedupeWindow time.Duration) (int64, bool, error) {
	return s.enqueueEventWithPolicy(ctx, "", kind, deciderID, detail, required, dedupeWindow)
}

// EnqueueEventOnceWithPolicy uses a caller-owned occurrence key instead of a
// time window. It is intended for durable domain facts such as one task/deadline
// occurrence, where a lease retry must resolve to the original event forever.
func (s *Store) EnqueueEventOnceWithPolicy(ctx context.Context, sourceKey, kind string, deciderID int64, detail string, required bool) (int64, bool, error) {
	return s.enqueueEventWithPolicy(ctx, strings.TrimSpace(sourceKey), kind, deciderID, detail, required, 0)
}

func (s *Store) enqueueEventWithPolicy(ctx context.Context, sourceKey, kind string, deciderID int64, detail string, required bool, dedupeWindow time.Duration) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	key := fmt.Sprintf("window|%s|%d|%s", kind, deciderID, detail)
	if sourceKey != "" {
		key = fmt.Sprintf("source|%d|%s", deciderID, sourceKey)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return 0, false, err
	}
	var existing int64
	var existingRequired bool
	var existingKind, existingDetail, existingStatus, existingOutcome string
	if sourceKey != "" {
		err = tx.QueryRow(ctx,
			`SELECT id, notification_required, kind, detail, status, outcome
			   FROM events WHERE decider_id=$1 AND source_key=$2 FOR UPDATE`, deciderID, sourceKey).
			Scan(&existing, &existingRequired, &existingKind, &existingDetail, &existingStatus, &existingOutcome)
	} else {
		err = tx.QueryRow(ctx,
			`SELECT id, notification_required, kind, detail, status, outcome
			   FROM events WHERE kind=$1 AND decider_id=$2 AND detail=$3 AND created_at > now()-$4::interval
			  ORDER BY id DESC LIMIT 1 FOR UPDATE`, kind, deciderID, detail, fmt.Sprintf("%f seconds", dedupeWindow.Seconds())).
			Scan(&existing, &existingRequired, &existingKind, &existingDetail, &existingStatus, &existingOutcome)
	}
	if err == nil {
		payloadConflict := sourceKey != "" && (existingKind != kind || existingDetail != detail)
		wake := false
		if required {
			delivered := existingStatus == "done" && (existingOutcome == EventOutcomeHandled || existingOutcome == EventOutcomeFallback)
			reopen := (existingStatus == "done" || existingStatus == "failed") && !delivered
			// A stable required occurrence already owns an at-most-once transport
			// key. Reopening its terminal event would only regenerate text and churn
			// state; the notification ledger deliberately will not resend it. The one
			// valid upgrade is an older optional occurrence that was skipped/failed.
			if sourceKey != "" && existingRequired {
				reopen = false
			}
			if !existingRequired || reopen {
				if _, err := tx.Exec(ctx,
					`UPDATE events
				    SET notification_required=TRUE,
				        status=CASE WHEN $2 THEN 'pending' ELSE status END,
				        attempts=CASE WHEN $2 THEN 0 ELSE attempts END,
				        outcome=CASE WHEN $2 THEN '' ELSE outcome END,
				        reply=CASE WHEN $2 THEN '' ELSE reply END,
				        delivery_mode=CASE WHEN $2 THEN '' ELSE delivery_mode END,
				        available_at=CASE WHEN $2 THEN now() ELSE available_at END,
				        claimed_at=CASE WHEN $2 THEN NULL ELSE claimed_at END,
				        handled_at=CASE WHEN $2 THEN NULL ELSE handled_at END,
				        last_error=CASE WHEN $2 THEN '' ELSE last_error END
				  WHERE id=$1`, existing, reopen); err != nil {
					return 0, false, err
				}
				wake = true
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, false, err
		}
		if payloadConflict {
			return existing, wake, ErrConflict
		}
		return existing, wake, nil
	}
	if wrapErr(err) != ErrNotFound {
		return 0, false, err
	}
	var id int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO events (source_key, kind, decider_id, detail, notification_required, status, handled_at)
		 VALUES ($1,$2,$3,$4,$5,'pending',NULL) RETURNING id`, sourceKey, kind, deciderID, detail, required).Scan(&id); err != nil {
		return 0, false, wrapErr(err)
	}
	return id, true, tx.Commit(ctx)
}

func (s *Store) DueEvents(ctx context.Context, now time.Time, limit int) ([]*Event, error) {
	if limit <= 0 || limit > 100 {
		limit = 32
	}
	stale := now.Add(-eventClaimLease)
	if _, err := s.pool.Exec(ctx,
		`UPDATE events SET status='failed', outcome=$4, claimed_at=NULL, handled_at=now(),
		        last_error=CASE WHEN last_error='' THEN 'retry budget exhausted after interrupted claim' ELSE last_error END
		  WHERE attempts >= $1 AND ((status='pending' AND available_at <= $2)
		    OR (status='processing' AND claimed_at <= $3))`,
		eventMaxAttempts, now, stale, EventOutcomeSendFailed); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`WITH due AS (
		   SELECT id FROM events
		    WHERE attempts < $3 AND available_at <= $1
		      AND (status='pending' OR (status='processing' AND claimed_at <= $2))
		    ORDER BY available_at, id LIMIT $4 FOR UPDATE SKIP LOCKED
		 )
		 UPDATE events e SET status='processing', claimed_at=$1, attempts=attempts+1
		 FROM due WHERE e.id=due.id RETURNING `+eventColsWithAlias("e"), now, stale, eventMaxAttempts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func eventColsWithAlias(alias string) string {
	cols := []string{"id", "source_key", "kind", "decider_id", "detail", "notification_required", "outcome", "reply", "status", "attempts", "available_at", "claimed_at", "delivery_mode", "last_error", "created_at", "handled_at"}
	for i := range cols {
		cols[i] = alias + "." + cols[i]
	}
	return strings.Join(cols, ", ")
}

func (s *Store) BeginEventDecision(ctx context.Context, id int64, claimAt time.Time) error {
	return s.execOne(ctx,
		`UPDATE events SET delivery_mode=$3, last_error=''
		 WHERE id=$1 AND status='processing' AND claimed_at=$2 AND reply=''`,
		id, claimAt, EventDeliveryModeGenerating)
}

func (s *Store) PrepareEventDelivery(ctx context.Context, id int64, claimAt time.Time, mode, reply string) error {
	return s.execOne(ctx,
		`UPDATE events SET delivery_mode=$3, reply=$4, last_error=''
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, mode, truncateRunes(reply, eventReplyMax))
}

// FinalizeEventSkip atomically completes an optional event only while its
// delivery policy still permits silence. EnqueueEventWithPolicy locks the same
// row before upgrading it, so a concurrent required duplicate either reopens a
// completed skip or makes this update return false; the critical event cannot
// be lost between a policy read and the final ack.
func (s *Store) FinalizeEventSkip(ctx context.Context, id int64, claimAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE events
		    SET status='done', outcome=$3, reply=$4, delivery_mode=$3,
		        claimed_at=NULL, handled_at=now(), last_error=''
		  WHERE id=$1 AND status='processing' AND claimed_at=$2
		    AND notification_required=FALSE`,
		id, claimAt, EventOutcomeSkipped, "跳过")
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) CompleteEvent(ctx context.Context, id int64, claimAt time.Time, outcome string) error {
	return s.execOne(ctx,
		`UPDATE events SET status='done', outcome=$3, claimed_at=NULL, handled_at=now(), last_error=''
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, outcome)
}

func (s *Store) RetryEvent(ctx context.Context, id int64, claimAt time.Time, attempts int, cause string) error {
	cause = truncateRunes(cause, 500)
	if attempts >= eventMaxAttempts {
		return s.execOne(ctx,
			`UPDATE events SET status='failed', outcome=$3, claimed_at=NULL, handled_at=now(), last_error=$4
			 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, EventOutcomeSendFailed, cause)
	}
	delay := time.Duration(1<<min(attempts, 6)) * time.Minute
	return s.execOne(ctx,
		`UPDATE events SET status='pending', claimed_at=NULL, available_at=now()+$3::interval, last_error=$4
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, fmt.Sprintf("%d seconds", int(delay.Seconds())), cause)
}

// truncateRunes 按 rune 数截断（不破坏 UTF-8），超出加省略号。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
