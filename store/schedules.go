package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 定时任务种类与状态。
const (
	ScheduleOnce   = "once"
	ScheduleRepeat = "repeat"
	ScheduleDaily  = "daily" // 每天 HH:MM（可选工作日过滤），时刻存 DailyAt

	ScheduleActive    = "active"
	ScheduleDone      = "done"
	ScheduleCancelled = "cancelled"

	// 投递模式。
	ScheduleModeMessage = "message" // 原文投递
	ScheduleModeAI      = "ai"      // Message 是指令：到点给目标用户跑一轮 AI，推送其产出

	// 目标。
	ScheduleTargetSelf = "self"
	ScheduleTargetAll  = "_all"

	ScheduleRecipientOptional  = "optional"
	ScheduleRecipientMandatory = "mandatory"

	// 领域自动化来源。调度器仍保持通用，领域入口用稳定来源标识实现幂等配置。
	ScheduleSourceTelegramGroupDigest = "telegram_group_digest"

	// SchedulePreferenceAll is the per-user default. A concrete schedule ID
	// overrides it for optional schedules. Mandatory schedules ignore both.
	SchedulePreferenceAll int64 = 0

	scheduleDeliveryLease        = 10 * time.Minute
	scheduleClaimBatch           = 128
	scheduleRecipientLease       = 6 * time.Minute
	scheduleRecipientBatch       = 128
	scheduleRecipientMaxAttempts = 5
)

// Schedule 一条定时任务。FireAt 是下次触发时间（UTC）。
// Target/Mode/DailyAt/Weekdays 让「作息问候」这类运营节奏完全由数据表达：
// 代码只有通用机制，具体政策（几点、对谁、说什么）由 AI 按对话动态落库。
type Schedule struct {
	ID        int64
	UserID    int64 // 目标为单人时=接收者；target=_all 时仅作创建者记录
	Kind      string
	Message   string // mode=message: 消息原文；mode=ai: 给引擎的指令
	FireAt    time.Time
	IntervalS int64
	Status    string
	LastFired *time.Time
	CreatedAt time.Time
	Target    string // self | _all | <用户ID>
	Mode      string // message | ai
	DailyAt   string // "HH:MM"（公司时区），kind=daily 用
	Weekdays  string // "1,2,3,4,5"（1=周一…7=周日），空=每天
	CreatedBy int64
	// SourceKind/SourceKey 把领域自动化稳定绑定到一条日程。普通提醒为空；
	// 领域工具可幂等更新自己的日程，不靠标题或消息文本查找。
	SourceKind string
	SourceKey  string
	// Title 是面向用户的名称；Message 可继续保存机器执行指令，不需要泄露到界面。
	Title string
	// SourceMessageID points to the user message that created or last updated
	// this schedule. Scheduled AI can recover the original wording and timestamp
	// instead of reinterpreting relative dates from the delivery day.
	SourceMessageID *int64
	// RecipientPolicy controls whether recipients may mute this schedule.
	// Existing and unspecified schedules are optional.
	RecipientPolicy string
	// DeliveryClaimedAt 标识 DueSchedules 当前认领租约；ack 必须携带同一值。
	DeliveryClaimedAt *time.Time
	// OccurrenceGeneration is the durable identity of the next occurrence.
	// FireAt remains display/scheduling data and may legitimately repeat.
	OccurrenceGeneration int64
}

type ScheduleView struct {
	Schedule
	ReceiverName    string
	CreatorName     string
	TargetsViewer   bool
	DeliveryEnabled bool
	LastDelivery    string
	DeliveryIssue   string `json:"-"`
}

// ScheduleDelivery 是一次日程触发对一个接收人的独立投递。日程本身只负责
// 生成 occurrence；每个接收人单独 claim/retry，避免部分失败导致整批重发。
type ScheduleDelivery struct {
	ID                   int64
	ScheduleID           int64
	OccurrenceAt         time.Time
	OccurrenceGeneration int64
	UserID               int64
	Mode                 string
	Message              string
	Title                string
	ResultText           string
	Status               string
	Attempts             int
	AvailableAt          time.Time
	ClaimedAt            *time.Time
	DeliveredAt          *time.Time
	LastError            string
	CreatedAt            time.Time
}

const scheduleDeliveryCols = `id, schedule_id, occurrence_at, occurrence_generation, user_id, mode, message, title, result_text, status, attempts, available_at, claimed_at, delivered_at, last_error, created_at`

func scanScheduleDelivery(row interface{ Scan(...any) error }) (*ScheduleDelivery, error) {
	var d ScheduleDelivery
	if err := row.Scan(&d.ID, &d.ScheduleID, &d.OccurrenceAt, &d.OccurrenceGeneration, &d.UserID, &d.Mode, &d.Message,
		&d.Title, &d.ResultText, &d.Status, &d.Attempts, &d.AvailableAt, &d.ClaimedAt, &d.DeliveredAt,
		&d.LastError, &d.CreatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &d, nil
}

const scheduleCols = `id, user_id, kind, message, fire_at, interval_s, status, last_fired, created_at, target, mode, daily_at, weekdays, created_by, delivery_claimed_at, source_kind, source_key, title, source_message_id, recipient_policy, occurrence_generation`

func scanSchedule(row interface{ Scan(...any) error }) (*Schedule, error) {
	var sc Schedule
	var sourceMessageID sql.NullInt64
	if err := row.Scan(&sc.ID, &sc.UserID, &sc.Kind, &sc.Message, &sc.FireAt,
		&sc.IntervalS, &sc.Status, &sc.LastFired, &sc.CreatedAt,
		&sc.Target, &sc.Mode, &sc.DailyAt, &sc.Weekdays, &sc.CreatedBy, &sc.DeliveryClaimedAt,
		&sc.SourceKind, &sc.SourceKey, &sc.Title, &sourceMessageID, &sc.RecipientPolicy, &sc.OccurrenceGeneration); err != nil {
		return nil, wrapErr(err)
	}
	if sourceMessageID.Valid {
		id := sourceMessageID.Int64
		sc.SourceMessageID = &id
	}
	return &sc, nil
}

// ScheduleChanges only asks the local scheduler to re-read the next deadline.
// Notifications can coalesce. Durable claims and recovery stay in PostgreSQL.
func (s *Store) ScheduleChanges() <-chan struct{} { return s.scheduleChanges }

func (s *Store) scheduleWritten(row interface{ Scan(...any) error }) (*Schedule, error) {
	sc, err := scanSchedule(row)
	if err == nil {
		select {
		case s.scheduleChanges <- struct{}{}:
		default:
		}
	}
	return sc, err
}

// NextUnclaimedSchedule uses the partial index on active fire times. The
// regular sweep handles expired leases and changes made by another instance.
func (s *Store) NextUnclaimedSchedule(ctx context.Context) (time.Time, error) {
	var at *time.Time
	err := s.pool.QueryRow(ctx, `SELECT min(fire_at) FROM schedules
		WHERE status = 'active' AND delivery_claimed_at IS NULL`).Scan(&at)
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// CreateSchedule 建定时任务（Target/Mode 空值归一为 self/message）。
func (s *Store) CreateSchedule(ctx context.Context, sc *Schedule) (*Schedule, error) {
	return s.scheduleWritten(s.pool.QueryRow(ctx,
		`INSERT INTO schedules (user_id, kind, message, fire_at, interval_s, target, mode, daily_at, weekdays, created_by, source_kind, source_key, title, source_message_id, recipient_policy)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) RETURNING `+scheduleCols,
		sc.UserID, sc.Kind, sc.Message, sc.FireAt, sc.IntervalS,
		nonEmpty(sc.Target, ScheduleTargetSelf), nonEmpty(sc.Mode, ScheduleModeMessage),
		sc.DailyAt, sc.Weekdays, sc.CreatedBy, strings.TrimSpace(sc.SourceKind), strings.TrimSpace(sc.SourceKey), strings.TrimSpace(sc.Title), sc.SourceMessageID,
		nonEmpty(sc.RecipientPolicy, ScheduleRecipientOptional)))
}

// UpsertAutomationSchedule 幂等创建或更新一个领域自动化日程。唯一身份是
// (created_by, source_kind, source_key)，普通提醒不设置 source，不受影响。
func (s *Store) UpsertAutomationSchedule(ctx context.Context, sc *Schedule) (*Schedule, error) {
	if sc == nil || strings.TrimSpace(sc.SourceKind) == "" || strings.TrimSpace(sc.SourceKey) == "" {
		return nil, fmt.Errorf("automation schedule requires source_kind and source_key")
	}
	return s.scheduleWritten(s.pool.QueryRow(ctx,
		`INSERT INTO schedules
		   (user_id, kind, message, fire_at, interval_s, target, mode, daily_at, weekdays, created_by, source_kind, source_key, title, source_message_id, recipient_policy)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE(NULLIF($15, ''), 'optional'))
		 ON CONFLICT (created_by, source_kind, source_key)
		 WHERE status = 'active' AND source_kind <> '' AND source_key <> ''
		 DO UPDATE SET
		   user_id = EXCLUDED.user_id,
		   kind = EXCLUDED.kind,
		   message = EXCLUDED.message,
		   fire_at = EXCLUDED.fire_at,
		   interval_s = EXCLUDED.interval_s,
		   target = EXCLUDED.target,
		   mode = EXCLUDED.mode,
		   daily_at = EXCLUDED.daily_at,
		   weekdays = EXCLUDED.weekdays,
		   title = EXCLUDED.title,
		   recipient_policy = CASE WHEN $15 = '' THEN schedules.recipient_policy ELSE EXCLUDED.recipient_policy END,
		   source_message_id = COALESCE(EXCLUDED.source_message_id, schedules.source_message_id),
		   last_fired = NULL,
		   delivery_claimed_at = NULL,
		   updated_at = now()
		 RETURNING `+scheduleCols,
		sc.UserID, sc.Kind, sc.Message, sc.FireAt, sc.IntervalS,
		nonEmpty(sc.Target, ScheduleTargetSelf), nonEmpty(sc.Mode, ScheduleModeMessage),
		sc.DailyAt, sc.Weekdays, sc.CreatedBy, strings.TrimSpace(sc.SourceKind), strings.TrimSpace(sc.SourceKey), strings.TrimSpace(sc.Title), sc.SourceMessageID,
		strings.TrimSpace(sc.RecipientPolicy)))
}

func (s *Store) ScheduleByID(ctx context.Context, id int64) (*Schedule, error) {
	return scanSchedule(s.pool.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules WHERE id = $1`, id))
}

func (s *Store) AutomationSchedule(ctx context.Context, createdBy int64, sourceKind, sourceKey string) (*Schedule, error) {
	return scanSchedule(s.pool.QueryRow(ctx,
		`SELECT `+scheduleCols+` FROM schedules
		 WHERE created_by = $1 AND source_kind = $2 AND source_key = $3 AND status = 'active'`,
		createdBy, strings.TrimSpace(sourceKind), strings.TrimSpace(sourceKey)))
}

// HasActiveAutomationSchedule 判断任一所有者是否启用了指定领域自动化。采集链路
// 用它保留自动化需要的事实，而不依赖某个用户的界面设置。
func (s *Store) HasActiveAutomationSchedule(ctx context.Context, sourceKind, sourceKey string) (bool, error) {
	var active bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM schedules
		    WHERE source_kind = $1 AND source_key = $2 AND status = 'active'
		 )`, strings.TrimSpace(sourceKind), strings.TrimSpace(sourceKey)).Scan(&active)
	return active, err
}

func (s *Store) CancelAutomationSchedule(ctx context.Context, createdBy int64, sourceKind, sourceKey string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id int64
	if err := tx.QueryRow(ctx,
		`UPDATE schedules SET status = 'cancelled', delivery_claimed_at = NULL, updated_at = now()
		 WHERE created_by = $1 AND source_kind = $2 AND source_key = $3 AND status = 'active'
		 RETURNING id`, createdBy, strings.TrimSpace(sourceKind), strings.TrimSpace(sourceKey)).Scan(&id); err != nil {
		return wrapErr(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE schedule_deliveries SET status = 'cancelled', claimed_at = NULL WHERE schedule_id = $1 AND status IN ('pending','processing')`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SchedulesOf 某用户可见的活跃定时任务：给我的 + 我创建的（含定向给他人的）。
func (s *Store) SchedulesOf(ctx context.Context, userID int64) ([]*Schedule, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+scheduleCols+` FROM schedules
		 WHERE (user_id = $1 OR created_by = $1 OR target = '_all' OR target = $1::text)
		   AND status = 'active' ORDER BY fire_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scs []*Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		scs = append(scs, sc)
	}
	return scs, rows.Err()
}

// SchedulesVisible 返回定时/自动化队列。superadmin 可看全局；普通用户只能看
// “发给我/我创建”的条目。status=active 默认只看活跃，all 包含 cancelled/done。
func (s *Store) SchedulesVisible(ctx context.Context, userID int64, superadmin bool, status string, limit int) ([]ScheduleView, error) {
	return s.SchedulePage(ctx, userID, superadmin, status, "", limit, 0)
}

// SchedulePage resolves #id within the same scope as browsing. LastDelivery
// describes only the viewer's own last receipt, even for a broadcast creator.
// Match the transport record to that exact receipt and recipient. Provider
// error text never leaves the database through this view.
func (s *Store) SchedulePage(ctx context.Context, userID int64, superadmin bool, status, search string, limit, offset int) ([]ScheduleView, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	status = strings.TrimSpace(status)
	where := []string{`($3 OR s.user_id = $2 OR s.created_by = $2 OR s.target = $2::text OR
		(s.target = '_all' AND (s.status = 'active' OR EXISTS (
		  SELECT 1 FROM schedule_deliveries vd WHERE vd.schedule_id = s.id AND vd.user_id = $2
		))))`}
	args := []any{limit, userID, superadmin, max(0, offset)}
	if search = strings.TrimSpace(search); search != "" {
		id, err := strconv.ParseInt(strings.TrimPrefix(search, "#"), 10, 64)
		if strings.HasPrefix(search, "#") && err == nil && id > 0 {
			where = append(where, "s.id = $5")
			args = append(args, id)
		} else {
			where = append(where, `(strpos(lower(s.title), lower($5)) > 0
			    OR (s.source_kind = '' AND strpos(lower(s.message), lower($5)) > 0)
			    OR strpos(lower(cu.name), lower($5)) > 0)`)
			args = append(args, search)
		}
	}
	switch status {
	case "", ScheduleActive:
		args = append(args, ScheduleActive)
		where = append(where, fmt.Sprintf("s.status = $%d", len(args)))
	case "all":
	default:
		args = append(args, status)
		where = append(where, fmt.Sprintf("s.status = $%d", len(args)))
	}
	args = append(args, telegramBlockedReason)
	blockedReasonParam := fmt.Sprintf("$%d", len(args))
	rows, err := s.pool.Query(ctx,
		`SELECT `+scheduleColsWithAlias("s")+`, coalesce(u.name, ''), coalesce(cu.name, ''),
		        (s.user_id = $2 OR s.target = $2::text OR
		          (s.target = '_all' AND (s.status = 'active' OR EXISTS (
		            SELECT 1 FROM schedule_deliveries td WHERE td.schedule_id = s.id AND td.user_id = $2
		          )))),
		        CASE WHEN s.recipient_policy = 'mandatory' THEN true ELSE coalesce(
		          (SELECT p.enabled FROM schedule_delivery_preferences p
		            WHERE p.user_id = $2 AND p.schedule_id = s.id),
		          (SELECT p.enabled FROM schedule_delivery_preferences p
		            WHERE p.user_id = $2 AND p.schedule_id = 0),
		          true) END,
		        coalesce((
		          SELECT CASE WHEN d.status='failed' AND (
		            SELECT n.status='failed' AND n.last_error ILIKE '%Forbidden: bot was blocked by the user%'
		            FROM notification_deliveries n
		            WHERE n.delivery_key='schedule-delivery:' || d.id::text AND n.user_id=$2
		          ) THEN 'telegram_blocked'
		            WHEN d.status='suppressed' AND d.result_text=`+blockedReasonParam+`
		            THEN 'telegram_blocked_suppressed' ELSE d.status END
		          FROM schedule_deliveries d WHERE d.schedule_id=s.id AND d.user_id=$2
		          ORDER BY d.occurrence_generation DESC LIMIT 1
		        ), '')
		   FROM schedules s
		   LEFT JOIN users u ON u.id = s.user_id
		   LEFT JOIN users cu ON cu.id = s.created_by
		  WHERE `+strings.Join(where, " AND ")+`
		  ORDER BY
		    CASE s.status WHEN 'active' THEN 0 WHEN 'done' THEN 1 ELSE 2 END,
		    CASE WHEN s.status = 'active' THEN s.fire_at END ASC,
		    CASE WHEN s.status <> 'active' THEN COALESCE(s.last_fired, s.updated_at, s.fire_at) END DESC,
		    s.id DESC
		  LIMIT $1 OFFSET $4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduleView{}
	for rows.Next() {
		var v ScheduleView
		var sourceMessageID sql.NullInt64
		if err := rows.Scan(&v.ID, &v.UserID, &v.Kind, &v.Message, &v.FireAt,
			&v.IntervalS, &v.Status, &v.LastFired, &v.CreatedAt,
			&v.Target, &v.Mode, &v.DailyAt, &v.Weekdays, &v.CreatedBy, &v.DeliveryClaimedAt,
			&v.SourceKind, &v.SourceKey, &v.Title, &sourceMessageID, &v.RecipientPolicy,
			&v.OccurrenceGeneration,
			&v.ReceiverName, &v.CreatorName, &v.TargetsViewer, &v.DeliveryEnabled, &v.LastDelivery); err != nil {
			return nil, wrapErr(err)
		}
		// Preserve the public delivery states. The reason describes this
		// occurrence only, not the user's current contact preferences.
		switch v.LastDelivery {
		case "telegram_blocked":
			v.DeliveryIssue, v.LastDelivery = "telegram_blocked", "failed"
		case "telegram_blocked_suppressed":
			v.DeliveryIssue, v.LastDelivery = "telegram_blocked", "suppressed"
		}
		if sourceMessageID.Valid {
			id := sourceMessageID.Int64
			v.SourceMessageID = &id
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SetScheduleDeliveryPreference changes only the caller's delivery policy. It
// never mutates the shared schedule. Disabling also suppresses already queued
// optional rows so an opt-out takes effect without waiting for the next
// occurrence. Mandatory schedules reject a concrete opt-out and are excluded
// from the all-schedules preference.
func (s *Store) SetScheduleDeliveryPreference(ctx context.Context, userID, scheduleID int64, enabled bool) error {
	if userID <= 0 || scheduleID < SchedulePreferenceAll {
		return fmt.Errorf("invalid schedule delivery preference")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if scheduleID > 0 {
		var recipientPolicy string
		if err := tx.QueryRow(ctx,
			`SELECT recipient_policy FROM schedules
			  WHERE id = $1 AND status = 'active'
			    AND (target = '_all' OR user_id = $2 OR target = $2::text)
			  FOR SHARE`, scheduleID, userID).Scan(&recipientPolicy); err != nil {
			return wrapErr(err)
		}
		if !enabled && recipientPolicy == ScheduleRecipientMandatory {
			return ErrConflict
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schedule_delivery_preferences (user_id, schedule_id, enabled)
		 VALUES ($1,$2,$3)
		 ON CONFLICT (user_id, schedule_id)
		 DO UPDATE SET enabled = EXCLUDED.enabled`, userID, scheduleID, enabled); err != nil {
		return err
	}
	if !enabled {
		where := `user_id = $1 AND status IN ('pending','processing')`
		args := []any{userID}
		if scheduleID > 0 {
			where += ` AND schedule_id = $2`
			args = append(args, scheduleID)
		} else {
			where += ` AND EXISTS (
			  SELECT 1 FROM schedules s
			   WHERE s.id = schedule_deliveries.schedule_id
			     AND s.recipient_policy = 'optional'
			     AND NOT EXISTS (SELECT 1 FROM schedule_delivery_preferences pref
			       WHERE pref.schedule_id=s.id AND pref.user_id=$1 AND pref.enabled)
			)`
		}
		if _, err := tx.Exec(ctx,
			`UPDATE schedule_deliveries
			    SET status='suppressed', claimed_at=NULL, last_error='',
			        result_text=CASE WHEN result_text='' THEN '接收人已关闭此类定时通知。' ELSE result_text END
			  WHERE `+where, args...); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

const scheduleDeliveryAllowedSQL = `CASE WHEN s.recipient_policy = 'mandatory' THEN true ELSE coalesce(
		   (SELECT p.enabled FROM schedule_delivery_preferences p
		     WHERE p.user_id = $1 AND p.schedule_id = s.id),
		   (SELECT p.enabled FROM schedule_delivery_preferences p
		     WHERE p.user_id = $1 AND p.schedule_id = 0),
		   true) END`

// ScheduleDeliveryAllowed first enforces the schedule's mandatory policy, then
// resolves a concrete override and the user's all-schedules default.
func (s *Store) ScheduleDeliveryAllowed(ctx context.Context, userID, scheduleID int64) (bool, error) {
	var enabled bool
	err := s.pool.QueryRow(ctx, `SELECT `+scheduleDeliveryAllowedSQL+`
		FROM schedules s WHERE s.id = $2`, userID, scheduleID).Scan(&enabled)
	return enabled, wrapErr(err)
}

// ScheduleDeliveryCurrent rejects stale claims, cancellations and opt-outs
// before generation and again before transport. A one-shot schedule is
// already "done" after fan-out and can still have a valid pending delivery.
func (s *Store) ScheduleDeliveryCurrent(ctx context.Context, d *ScheduleDelivery) (bool, error) {
	if d == nil || d.ClaimedAt == nil {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
	    SELECT 1 FROM schedule_deliveries d JOIN schedules s ON s.id=d.schedule_id
	    WHERE d.user_id=$1 AND d.schedule_id=$2 AND d.id=$3 AND d.claimed_at=$4
	     AND d.status='processing' AND s.status<>'cancelled' AND `+scheduleDeliveryAllowedSQL+`)`,
		d.UserID, d.ScheduleID, d.ID, *d.ClaimedAt).Scan(&ok)
	return ok, wrapErr(err)
}

func scheduleColsWithAlias(alias string) string {
	cols := strings.Split(scheduleCols, ", ")
	for i := range cols {
		cols[i] = alias + "." + cols[i]
	}
	return strings.Join(cols, ", ")
}

// CancelSchedule cancels a schedule owned by the caller.
func (s *Store) CancelSchedule(ctx context.Context, id, userID int64) error {
	return s.CancelScheduleVisible(ctx, id, userID, false)
}

// CancelScheduleVisible cancels an active schedule within the caller's
// ownership boundary. Superadmins may operate the global schedule queue;
// ordinary recipients change optional delivery through preferences instead of
// mutating another creator's schedule.
func (s *Store) CancelScheduleVisible(ctx context.Context, id, userID int64, superadmin bool) error {
	return s.CancelScheduleAtGeneration(ctx, id, userID, superadmin, 0)
}

func (s *Store) CancelScheduleAtGeneration(ctx context.Context, id, userID int64, superadmin bool, generation int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx,
		`UPDATE schedules SET status = 'cancelled', delivery_claimed_at = NULL, updated_at = now()
		 WHERE id = $1 AND ($3 OR created_by = $2) AND status = 'active'
		   AND ($4::bigint=0 OR occurrence_generation=$4)`, id, userID, superadmin, generation)
	if err != nil {
		return wrapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `UPDATE schedule_deliveries SET status = 'cancelled', claimed_at = NULL WHERE schedule_id = $1 AND status IN ('pending','processing')`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateScheduleTimingVisible is the timing-only compatibility entry point.
func (s *Store) UpdateScheduleTimingVisible(
	ctx context.Context,
	id, userID int64,
	superadmin bool,
	fireAt time.Time,
	intervalS int64,
	dailyAt, weekdays string,
	sourceMessageID *int64,
) (*Schedule, error) {
	return s.UpdateScheduleVisible(ctx, id, userID, superadmin, fireAt, intervalS, dailyAt, weekdays, sourceMessageID, nil)
}

// UpdateScheduleVisible changes timing and, when supplied, the recipient
// policy of a schedule owned by the caller. Audience, execution mode, source
// identity, content and history stay attached to the same row.
func (s *Store) UpdateScheduleVisible(
	ctx context.Context,
	id, userID int64,
	superadmin bool,
	fireAt time.Time,
	intervalS int64,
	dailyAt, weekdays string,
	sourceMessageID *int64,
	recipientPolicy *string,
) (*Schedule, error) {
	return s.UpdateScheduleAtGeneration(ctx, id, userID, superadmin, fireAt, intervalS, dailyAt, weekdays, sourceMessageID, recipientPolicy, 0)
}

func (s *Store) UpdateScheduleAtGeneration(
	ctx context.Context, id, userID int64, superadmin bool, fireAt time.Time, intervalS int64,
	dailyAt, weekdays string, sourceMessageID *int64, recipientPolicy *string, generation int64,
) (*Schedule, error) {
	if recipientPolicy != nil && *recipientPolicy != ScheduleRecipientOptional && *recipientPolicy != ScheduleRecipientMandatory {
		return nil, fmt.Errorf("invalid schedule recipient policy")
	}
	return s.scheduleWritten(s.pool.QueryRow(ctx,
		`UPDATE schedules SET
		   fire_at = $4,
		   interval_s = $5,
		   daily_at = $6,
		   weekdays = $7,
		   source_message_id = COALESCE($8, source_message_id),
		   recipient_policy = COALESCE($9, recipient_policy),
		   delivery_claimed_at = NULL,
		   updated_at = now()
		 WHERE id = $1 AND ($3 OR created_by = $2) AND status = 'active'
		   AND ($10::bigint=0 OR occurrence_generation=$10)
		 RETURNING `+scheduleCols,
		id, userID, superadmin, fireAt, intervalS, dailyAt, weekdays, sourceMessageID, recipientPolicy, generation))
}

// DueSchedules 原子认领到期任务。这里只写短租约，不推进 fire_at/状态；
// 调度器投递成功后调用 MarkScheduleDelivered ack。进程崩溃或发送失败时，
// 租约过期后可重试，避免提醒被提前标记为已发送而丢失。
func (s *Store) DueSchedules(ctx context.Context, now time.Time) ([]*Schedule, error) {
	stale := now.Add(-scheduleDeliveryLease)
	rows, err := s.pool.Query(ctx,
		`WITH due AS (
		   SELECT id FROM schedules
		    WHERE status = 'active' AND fire_at <= $1
		      AND (delivery_claimed_at IS NULL OR delivery_claimed_at <= $2)
		    ORDER BY fire_at, id
		    LIMIT $3
		    FOR UPDATE SKIP LOCKED
		 )
		 UPDATE schedules s SET delivery_claimed_at = $1
		 FROM due WHERE s.id = due.id
		 RETURNING `+scheduleColsWithAlias("s"), now, stale, scheduleClaimBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scs []*Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		scs = append(scs, sc)
	}
	return scs, rows.Err()
}

// ReleaseScheduleClaim 释放尚未开始执行的认领，让下一轮调度可立即重试。
func (s *Store) ReleaseScheduleClaim(ctx context.Context, id, occurrenceGeneration int64, claimAt time.Time) error {
	return s.execOne(ctx,
		`UPDATE schedules SET delivery_claimed_at = NULL
		 WHERE id = $1 AND occurrence_generation = $2 AND delivery_claimed_at = $3`, id, occurrenceGeneration, claimAt)
}

// MarkScheduleDelivered ack 一次成功投递并推进下一次触发时间。
func (s *Store) MarkScheduleDelivered(ctx context.Context, id, occurrenceGeneration int64, claimAt, firedAt time.Time, nextFireAt *time.Time, done bool) error {
	status := ScheduleActive
	if done {
		status = ScheduleDone
	}
	return s.execOne(ctx,
		`UPDATE schedules SET
		   last_fired = $2,
		   status = $3,
		   fire_at = COALESCE($4, fire_at),
		   delivery_claimed_at = NULL,
		   updated_at = now()
		 WHERE id = $1 AND occurrence_generation = $5 AND delivery_claimed_at = $6`,
		id, firedAt, status, nextFireAt, occurrenceGeneration, claimAt)
}

// FanOutScheduleOccurrence 原子完成两件事：为本次 occurrence 创建逐人投递记录，
// 并推进日程到下一次。进程在事务后崩溃也只会留下可重试的 recipient rows。
func (s *Store) FanOutScheduleOccurrence(ctx context.Context, sc *Schedule, userIDs []int64, firedAt time.Time, nextFireAt *time.Time, done bool) error {
	if sc == nil || sc.DeliveryClaimedAt == nil {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, userID := range userIDs {
		if userID <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schedule_deliveries (schedule_id, occurrence_at, occurrence_generation, user_id, mode, message, title)
			 VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (schedule_id, occurrence_generation, user_id) DO NOTHING`,
			sc.ID, sc.FireAt, sc.OccurrenceGeneration, userID, sc.Mode, sc.Message, sc.Title); err != nil {
			return err
		}
	}
	status := ScheduleActive
	if done {
		status = ScheduleDone
	}
	tag, err := tx.Exec(ctx,
		`UPDATE schedules SET last_fired=$2, status=$3, fire_at=COALESCE($4, fire_at),
		 updated_at=now(), delivery_claimed_at=NULL
		 WHERE id=$1 AND occurrence_generation=$5 AND delivery_claimed_at=$6`,
		sc.ID, firedAt, status, nextFireAt, sc.OccurrenceGeneration, *sc.DeliveryClaimedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// DueScheduleDeliveries 原子认领逐接收人投递。processing 租约过期会重领；
// 达到最大尝试次数后置 failed，不再无限轰炸。
func (s *Store) DueScheduleDeliveries(ctx context.Context, now time.Time) ([]*ScheduleDelivery, error) {
	stale := now.Add(-scheduleRecipientLease)
	if _, err := s.pool.Exec(ctx,
		`UPDATE schedule_deliveries SET status='failed', claimed_at=NULL,
		        last_error=CASE WHEN last_error='' THEN 'retry budget exhausted after interrupted claim' ELSE last_error END
		  WHERE attempts >= $1 AND ((status='pending' AND available_at <= $2)
		    OR (status='processing' AND claimed_at <= $3))`, scheduleRecipientMaxAttempts, now, stale); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`WITH due AS (
		   SELECT id FROM schedule_deliveries
		    WHERE attempts < $3 AND available_at <= $1
		      AND (status = 'pending' OR (status = 'processing' AND claimed_at <= $2))
		    ORDER BY available_at, id LIMIT $4 FOR UPDATE SKIP LOCKED
		 )
		 UPDATE schedule_deliveries d
		    SET status='processing', claimed_at=$1, attempts=attempts+1
		   FROM due WHERE d.id=due.id
		 RETURNING `+scheduleDeliveryColsWithAlias("d"), now, stale, scheduleRecipientMaxAttempts, scheduleRecipientBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ScheduleDelivery
	for rows.Next() {
		d, err := scanScheduleDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func scheduleDeliveryColsWithAlias(alias string) string {
	parts := strings.Split(scheduleDeliveryCols, ", ")
	for i := range parts {
		parts[i] = alias + "." + parts[i]
	}
	return strings.Join(parts, ", ")
}

func (s *Store) MarkScheduleDeliveryDelivered(ctx context.Context, id int64, claimAt, deliveredAt time.Time) error {
	return s.execOne(ctx,
		`UPDATE schedule_deliveries SET status='delivered', delivered_at=$3, claimed_at=NULL, last_error=''
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, deliveredAt)
}

func (s *Store) MarkScheduleDeliverySuppressed(ctx context.Context, id int64, claimAt time.Time, reason string) error {
	return s.execOne(ctx,
		`UPDATE schedule_deliveries
		    SET status='suppressed', result_text=$3, claimed_at=NULL, last_error=''
		  WHERE id=$1 AND status='processing' AND claimed_at=$2`,
		id, claimAt, truncateRunes(strings.TrimSpace(reason), 12000))
}

// PrepareScheduleDeliveryResult stores the exact AI-generated message before
// transport. Reclaims reuse it to resolve the same at-most-once delivery key
// without another model turn or an ambiguous resend.
func (s *Store) PrepareScheduleDeliveryResult(ctx context.Context, id int64, claimAt time.Time, result string) error {
	return s.execOne(ctx,
		`UPDATE schedule_deliveries SET result_text=$3, last_error=''
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`,
		id, claimAt, truncateRunes(result, 12000))
}

// MarkScheduleDeliveryFailed records a permanent recipient-specific failure.
// Callers should reserve RetryScheduleDelivery for transient generation, storage,
// or transport failures so inactive/deleted recipients do not consume retry slots.
func (s *Store) MarkScheduleDeliveryFailed(ctx context.Context, id int64, claimAt time.Time, cause string) error {
	return s.execOne(ctx,
		`UPDATE schedule_deliveries SET status='failed', claimed_at=NULL, last_error=$3
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, truncateRunes(cause, 500))
}

func (s *Store) ReleaseScheduleDeliveryClaim(ctx context.Context, id int64, claimAt time.Time) error {
	return s.execOne(ctx,
		`UPDATE schedule_deliveries SET status='pending', claimed_at=NULL, attempts=greatest(attempts-1, 0)
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt)
}

func (s *Store) RetryScheduleDelivery(ctx context.Context, id int64, claimAt time.Time, attempts int, cause string) error {
	if attempts >= scheduleRecipientMaxAttempts {
		return s.execOne(ctx,
			`UPDATE schedule_deliveries SET status='failed', claimed_at=NULL, last_error=$3
			 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, truncateRunes(cause, 500))
	}
	delay := time.Duration(1<<min(attempts, 6)) * time.Minute
	return s.execOne(ctx,
		`UPDATE schedule_deliveries SET status='pending', claimed_at=NULL, available_at=now()+$3::interval, last_error=$4
		 WHERE id=$1 AND status='processing' AND claimed_at=$2`, id, claimAt, fmt.Sprintf("%d seconds", int(delay.Seconds())), truncateRunes(cause, 500))
}

// UpdateScheduleFireAt 修正下次触发时间（daily 的工作日跳过/时区校正）。
func (s *Store) UpdateScheduleFireAt(ctx context.Context, id int64, fireAt time.Time) error {
	return s.execOne(ctx,
		`UPDATE schedules SET fire_at = $2, updated_at = now() WHERE id = $1 AND status = 'active'`, id, fireAt)
}

// ReconcileScheduleTimezone rebases active daily schedules when the configured
// company timezone changes. DailyAt is wall-clock data, while FireAt is an
// absolute instant; persisting the timezone marker keeps ordinary restarts from
// moving overdue schedules and preserves their normal catch-up behavior.
func (s *Store) ReconcileScheduleTimezone(ctx context.Context, after time.Time, tz *time.Location) (changed bool, updated int, err error) {
	if tz == nil {
		tz = time.Local
	}
	timezone := tz.String()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO kv_state (key, value) VALUES ($1, '')
		 ON CONFLICT (key) DO NOTHING`, KVSchedulerTimezone); err != nil {
		return false, 0, err
	}
	var previous string
	err = tx.QueryRow(ctx, `SELECT value FROM kv_state WHERE key = $1 FOR UPDATE`, KVSchedulerTimezone).Scan(&previous)
	if err != nil {
		return false, 0, err
	}
	if previous == timezone {
		if err := tx.Commit(ctx); err != nil {
			return false, 0, err
		}
		return false, 0, nil
	}

	rows, err := tx.Query(ctx,
		`SELECT id, daily_at, weekdays FROM schedules
		  WHERE kind = $1 AND status = $2
		  ORDER BY id FOR UPDATE`, ScheduleDaily, ScheduleActive)
	if err != nil {
		return false, 0, err
	}
	type dailySchedule struct {
		id                int64
		dailyAt, weekdays string
	}
	var schedules []dailySchedule
	for rows.Next() {
		var id int64
		var dailyAt, weekdays string
		if err := rows.Scan(&id, &dailyAt, &weekdays); err != nil {
			rows.Close()
			return false, 0, err
		}
		schedules = append(schedules, dailySchedule{id: id, dailyAt: dailyAt, weekdays: weekdays})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, 0, err
	}
	for _, sc := range schedules {
		next := NextDailyFire(after, sc.dailyAt, sc.weekdays, tz)
		if _, err := tx.Exec(ctx,
			`UPDATE schedules
			    SET fire_at = $2, delivery_claimed_at = NULL, updated_at = now()
			  WHERE id = $1 AND status = $3`, sc.id, next, ScheduleActive); err != nil {
			return false, 0, err
		}
		updated++
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO kv_state (key, value) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, KVSchedulerTimezone, timezone); err != nil {
		return false, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, err
	}
	return true, updated, nil
}

// NextDailyFire 计算 after 之后、时刻为 dailyAt（HH:MM，tz 时区）、且落在
// weekdays 过滤内的最近触发时间（UTC）。dailyAt 非法或 weekdays 全非法时
// 兜底 after+24h。纯函数，调度器与工具层共用。
func NextDailyFire(after time.Time, dailyAt, weekdays string, tz *time.Location) time.Time {
	var hh, mm int
	if _, err := fmt.Sscanf(dailyAt, "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return after.Add(24 * time.Hour).UTC()
	}
	if tz == nil {
		tz = time.UTC
	}
	local := after.In(tz)
	// Iterate calendar dates and rebuild the requested wall time each day.
	// A skipped hour may normalize backwards. Advance it through the gap
	// for this occurrence only, without changing the following day's hour.
	date := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	for range 9 {
		y, m, d := date.Date()
		date = date.AddDate(0, 0, 1)
		cand := time.Date(y, m, d, hh, mm, 0, 0, tz)
		if cand.Day() != d || !WeekdayAllowed(cand.Weekday(), weekdays) {
			continue
		}
		if gap := (hh-cand.Hour())*60 + mm - cand.Minute(); gap > 0 {
			cand = cand.Add(time.Duration(gap) * time.Minute)
		}
		if cand.After(after) {
			return cand.UTC()
		}
	}
	return after.Add(24 * time.Hour).UTC()
}

// WeekdayAllowed weekdays 形如 "1,2,3,4,5"（1=周一…7=周日），空=每天。
func WeekdayAllowed(wd time.Weekday, weekdays string) bool {
	if strings.TrimSpace(weekdays) == "" {
		return true
	}
	n := int(wd)
	if n == 0 {
		n = 7 // 周日
	}
	for _, part := range strings.Split(weekdays, ",") {
		if strings.TrimSpace(part) == fmt.Sprint(n) {
			return true
		}
	}
	return false
}

// NextFireAt 全表最近一次触发时间（无活跃任务返回 ErrNotFound）。
func (s *Store) NextFireAt(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := s.pool.QueryRow(ctx,
		`SELECT fire_at FROM schedules WHERE status = 'active' ORDER BY fire_at LIMIT 1`).Scan(&t)
	return t, wrapErr(err)
}
