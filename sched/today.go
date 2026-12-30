package sched

import (
	"context"
	"fmt"
	"log/slog"
)

func (s *Scheduler) dayReminderPass(ctx context.Context) {
	rows, err := s.store.DueDayReminders(ctx)
	if err != nil {
		slog.Warn("读取稍后提醒失败", "err", err)
		return
	}
	for _, r := range rows {
		if !s.sendPool.trySubmit(ctx, func() {
			body, err := s.store.ClaimDayReminder(ctx, r)
			if err != nil || body == "" {
				return
			}
			delivery := s.send(ctx, fmt.Sprintf("day-reminder:%d", r.ID), r.UserID, body)
			if delivery.Settled() {
				if err = s.store.FinishDayReminder(ctx, r); err != nil {
					slog.Warn("结束稍后提醒失败", "id", r.ID, "err", err)
				}
			}
		}) {
			break
		}
	}
}
