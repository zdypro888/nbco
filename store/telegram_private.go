package store

import (
	"context"
	"time"
)

// ObserveTelegramPrivate records reachability only for a linked private chat.
// Telegram timestamps have second precision. The update ID breaks ties within
// a second, but IDs can jump after inactivity. A send observation uses ID 0.
func (s *Store) ObserveTelegramPrivate(ctx context.Context, botID, chatID int64, at time.Time, updateID int64, blocked bool) error {
	if botID <= 0 || chatID <= 0 || at.IsZero() || updateID < 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO telegram_private_delivery
        (bot_id,chat_id,user_id,observed_at,update_id,blocked)
        SELECT $1,$2,i.user_id,$3,$4,$5 FROM identities i
        WHERE i.provider='telegram' AND i.external_id=$2::bigint::text AND i.chat_ref=i.external_id
        ON CONFLICT (bot_id,chat_id) DO UPDATE SET
          user_id=EXCLUDED.user_id,observed_at=EXCLUDED.observed_at,
          update_id=EXCLUDED.update_id,blocked=EXCLUDED.blocked
        WHERE (date_trunc('second', EXCLUDED.observed_at), EXCLUDED.update_id, EXCLUDED.observed_at) >
              (date_trunc('second', telegram_private_delivery.observed_at),
               telegram_private_delivery.update_id, telegram_private_delivery.observed_at)`,
		botID, chatID, at, updateID, blocked)
	return wrapErr(err)
}

const telegramBlockedReason = "接收人已屏蔽 Telegram 机器人，本次定时提醒已跳过。"

// SuppressBlockedTelegramReminder settles only the current, unattempted
// occurrence. A previous transport claim must be reconciled by SendOnce, even
// if the recipient has blocked the bot since then.
func (s *Store) SuppressBlockedTelegramReminder(ctx context.Context, botID int64, d *ScheduleDelivery) (bool, error) {
	if botID <= 0 || d == nil || d.ClaimedAt == nil || d.Mode != ScheduleModeMessage {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE schedule_deliveries d
        SET status='suppressed', result_text=$5, claimed_at=NULL, last_error=''
        FROM schedules s, identities i, telegram_private_delivery p
        WHERE d.id=$1 AND d.claimed_at=$2 AND d.user_id=$3 AND d.status='processing'
          AND d.mode='message' AND s.id=d.schedule_id AND s.kind IN ('daily','repeat')
          AND s.recipient_policy='optional' AND s.status<>'cancelled'
          AND i.user_id=d.user_id AND i.provider='telegram' AND i.chat_ref=i.external_id
          AND p.bot_id=$4 AND p.blocked AND p.user_id=d.user_id AND p.chat_id::text=i.chat_ref
          AND NOT EXISTS (SELECT 1 FROM notification_deliveries n
                          WHERE n.delivery_key='schedule-delivery:'||d.id::text)`,
		d.ID, *d.ClaimedAt, d.UserID, botID, telegramBlockedReason)
	return tag.RowsAffected() == 1, wrapErr(err)
}
