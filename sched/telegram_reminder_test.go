package sched

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/gateway/telegram"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
)

func TestTelegramPrivateReminder(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	linked := func(id string) int64 {
		t.Helper()
		u, err := db.CreateUser(ctx, "member"+id, false, store.Identity{Provider: telegram.Provider, ExternalID: id, ChatRef: id})
		must(err)
		return u.ID
	}
	user, peer := linked("12"), linked("13")
	var attempts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer api.Close()
	start := func(botID int) *Scheduler {
		t.Helper()
		g, err := telegram.New(fmt.Sprintf("%d:fixture", botID), api.URL, "", db, nil, nil, nil, "", "", "", nil, t.TempDir(), "", "", time.UTC)
		must(err)
		hub := notify.NewHubWithInbox(db, telegram.Provider)
		hub.Set(notify.Func(g.Send)) // local fixture; no polling or handshake
		s := New(db, hub, nil, nil, telegram.Provider, time.UTC, -1, 1)
		s.SetReminderFilter(g.SuppressBlockedReminder)
		return s
	}
	now := time.Now().UTC()
	makeDelivery := func(target int64, kind, mode, policy string) *store.ScheduleDelivery {
		t.Helper()
		sc, err := db.CreateSchedule(ctx, &store.Schedule{UserID: target, CreatedBy: target, Kind: kind, Mode: mode, RecipientPolicy: policy,
			FireAt: now.Add(-time.Minute), IntervalS: 3600, Message: "reminder", DailyAt: "11:00"})
		must(err)
		due, err := db.DueSchedules(ctx, now)
		must(err)
		if len(due) != 1 || due[0].ID != sc.ID {
			t.Fatalf("unexpected due: %+v", due)
		}
		later := now.Add(time.Hour)
		must(db.FanOutScheduleOccurrence(ctx, due[0], []int64{target}, now, &later, kind == store.ScheduleOnce))
		rows, err := db.DueScheduleDeliveries(ctx, now.Add(time.Second))
		must(err)
		if len(rows) != 1 {
			t.Fatalf("unexpected deliveries: %+v", rows)
		}
		return rows[0]
	}
	reminder := func(uid int64) *store.ScheduleDelivery {
		return makeDelivery(uid, store.ScheduleDaily, store.ScheduleModeMessage, store.ScheduleRecipientOptional)
	}
	check := func(d *store.ScheduleDelivery, status, issue string, count int32) {
		t.Helper()
		rows, err := db.SchedulePage(ctx, d.UserID, false, "all", fmt.Sprintf("#%d", d.ScheduleID), 1, 0)
		must(err)
		if len(rows) != 1 || rows[0].LastDelivery != status || rows[0].DeliveryIssue != issue || !rows[0].DeliveryEnabled || attempts.Load() != count {
			t.Fatalf("expected %s/%s count=%d, got %+v count=%d", status, issue, count, rows, attempts.Load())
		}
	}
	first := reminder(user)
	start(31).deliverScheduleRecipient(ctx, first)
	check(first, "failed", "telegram_blocked", 1)

	s := start(31)
	skip := reminder(user)
	s.deliverScheduleRecipient(ctx, skip)
	check(skip, "suppressed", "telegram_blocked", 1)
	var receiptCount int
	must(db.Pool().QueryRow(ctx, `SELECT count(*) FROM notification_deliveries WHERE delivery_key=$1`, fmt.Sprintf("schedule-delivery:%d", skip.ID)).Scan(&receiptCount))
	inbox, err := db.InboxPage(ctx, user, 0)
	must(err)
	if receiptCount != 0 || len(inbox.Messages) != 0 {
		t.Fatal("suppression must not claim transport or switch channels")
	}
	got, err := db.ProductHealthStats(ctx, now.Add(-time.Hour))
	must(err)
	if got.DeliveryFailures24H != 1 || got.TelegramBlockedNotifications24H != 1 || got.TelegramBlockedRecipients24H != 1 ||
		got.TelegramSkippedReminders24H != 1 || got.NotificationFailures24H != 1 || got.TelegramDeliveryFailures != 1 {
		t.Fatalf("unexpected counters: %+v", got)
	}
	other := reminder(peer)
	s.deliverScheduleRecipient(ctx, other)
	check(other, "delivered", "", 2)
	otherBot := reminder(user)
	start(32).deliverScheduleRecipient(ctx, otherBot)
	check(otherBot, "delivered", "", 3)
	for _, d := range []*store.ScheduleDelivery{
		makeDelivery(user, store.ScheduleOnce, store.ScheduleModeMessage, store.ScheduleRecipientOptional),
		makeDelivery(user, store.ScheduleDaily, store.ScheduleModeMessage, store.ScheduleRecipientMandatory),
		makeDelivery(user, store.ScheduleRepeat, store.ScheduleModeAI, store.ScheduleRecipientOptional),
	} {
		stopped, err := s.suppressReminder(ctx, d)
		must(err)
		if stopped {
			t.Fatalf("should not suppress %+v", d)
		}
	}
	replay := reminder(user)
	_, _, err = db.BeginNotificationDelivery(ctx, fmt.Sprintf("schedule-delivery:%d", replay.ID), user, "hash")
	must(err)
	stopped, err := s.suppressReminder(ctx, replay)
	must(err)
	if stopped {
		t.Fatal("must honor existing transport receipt")
	}
	must(db.ObserveTelegramPrivate(ctx, 31, 12, now.Add(time.Minute), 10, false))
	must(db.ObserveTelegramPrivate(ctx, 31, 12, now.Add(10*time.Second), 9, true))
	s.deliverScheduleRecipient(ctx, skip)
	check(skip, "suppressed", "telegram_blocked", 3)
	resumed := reminder(user)
	s.deliverScheduleRecipient(ctx, resumed)
	check(resumed, "delivered", "", 4)
	check(first, "failed", "telegram_blocked", 4)
}
