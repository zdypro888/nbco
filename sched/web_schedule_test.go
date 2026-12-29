package sched

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
)

func TestWebScheduleDeliveryRechecksClaimAndPreferences(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	user, err := db.CreateUser(ctx, "viewer", false, store.Identity{Provider: "test", ExternalID: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.IssueAPIToken(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	scheduler := New(db, notify.NewHubWithInbox(db, "telegram"), nil, nil, "web", time.UTC, -1, 1)
	now := time.Now().UTC()
	create := func(kind, body string) *store.ScheduleDelivery {
		t.Helper()
		saved, err := db.CreateSchedule(ctx, &store.Schedule{
			UserID: user.ID, CreatedBy: user.ID, Kind: kind, FireAt: now.Add(-time.Minute), IntervalS: 3600, Message: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		due, err := db.DueSchedules(ctx, now)
		if err != nil || len(due) != 1 || due[0].ID != saved.ID {
			t.Fatalf("due %+v %v", due, err)
		}
		var next *time.Time
		if kind == store.ScheduleRepeat {
			later := now.Add(time.Hour)
			next = &later
		}
		if err := db.FanOutScheduleOccurrence(ctx, due[0], []int64{user.ID}, now, next, next == nil); err != nil {
			t.Fatal(err)
		}
		deliveries, err := db.DueScheduleDeliveries(ctx, now.Add(time.Second))
		if err != nil || len(deliveries) != 1 {
			t.Fatalf("deliveries %+v %v", deliveries, err)
		}
		return deliveries[0]
	}
	check := func(want int) {
		t.Helper()
		messages, err := db.InboxPage(ctx, user.ID, 0)
		if err != nil || messages.Unread != want || len(messages.Messages) != want {
			t.Fatalf("inbox %+v %v", messages, err)
		}
		for _, m := range messages.Messages {
			if strings.Contains(m.Text, "blocked") {
				t.Fatal(m)
			}
		}
	}
	once := create(store.ScheduleOnce, "valid once")
	scheduler.deliverScheduleRecipient(ctx, once)
	scheduler.deliverScheduleRecipient(ctx, once)
	check(1)
	d := create(store.ScheduleRepeat, "blocked cancellation")
	if err := db.CancelSchedule(ctx, d.ScheduleID, user.ID); err != nil {
		t.Fatal(err)
	}
	scheduler.deliverScheduleRecipient(ctx, d)
	check(1)
	d = create(store.ScheduleRepeat, "blocked mute")
	if err := db.SetScheduleDeliveryPreference(ctx, user.ID, d.ScheduleID, false); err != nil {
		t.Fatal(err)
	}
	if err := db.SetScheduleDeliveryPreference(ctx, user.ID, d.ScheduleID, true); err != nil {
		t.Fatal(err)
	}
	scheduler.deliverScheduleRecipient(ctx, d)
	check(1)
	d = create(store.ScheduleRepeat, "explicit opt-in")
	if err := db.SetScheduleDeliveryPreference(ctx, user.ID, d.ScheduleID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetScheduleDeliveryPreference(ctx, user.ID, store.SchedulePreferenceAll, false); err != nil {
		t.Fatal(err)
	}
	if err := db.ReleaseScheduleDeliveryClaim(ctx, d.ID, *d.ClaimedAt); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := db.DueScheduleDeliveries(ctx, now.Add(2*time.Second))
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("reclaim %+v %v", reclaimed, err)
	}
	scheduler.deliverScheduleRecipient(ctx, d)
	check(1)
	scheduler.deliverScheduleRecipient(ctx, reclaimed[0])
	check(2)
	rows, err := db.SchedulePage(ctx, user.ID, false, "all", "opt-in", 10, 0)
	if err != nil || len(rows) != 1 || rows[0].LastDelivery != "delivered" {
		t.Fatalf("queue %+v %v", rows, err)
	}
}

func TestSchedulerWakesForNewAndRescheduledReminders(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	db := openSchedulerTestStore(t)
	user, err := db.CreateUser(ctx, "viewer", false, store.Identity{Provider: "test", ExternalID: "local"})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_, err = db.IssueAPIToken(ctx, user.ID)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runner := New(db, notify.NewHubWithInbox(db, ""), nil, nil, "web", time.UTC, -1, 1)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runner.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	create := func(at time.Time) *store.Schedule {
		t.Helper()
		sc, err := db.CreateSchedule(ctx, &store.Schedule{
			UserID: user.ID, CreatedBy: user.ID, Kind: store.ScheduleOnce, FireAt: at, Message: "check-in",
		})
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	await := func(sc *store.Schedule, count int) {
		t.Helper()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				t.Fatal("reminder was not delivered between polls")
			case <-ticker.C:
				var at *time.Time
				if err := db.Pool().QueryRow(ctx, `SELECT max(delivered_at) FROM schedule_deliveries WHERE schedule_id=$1`, sc.ID).Scan(&at); err != nil {
					t.Fatal(err)
				}
				if at == nil {
					continue
				}
				if at.Before(sc.FireAt) {
					t.Fatal("delivered early", *at, sc.FireAt)
				}
				if n, err := db.InboxUnread(ctx, user.ID); err != nil || n != count {
					t.Fatalf("unread: %d %v", n, err)
				}
				t.Logf("delivery %d took %v after its deadline", count, at.Sub(sc.FireAt))
				return
			}
		}
	}
	await(create(time.Now().Add(400*time.Millisecond)), 1)
	far := create(time.Now().Add(time.Hour))
	await(create(time.Now().Add(400*time.Millisecond)), 2)
	soon, err := db.UpdateScheduleAtGeneration(ctx, far.ID, user.ID, false, time.Now().Add(400*time.Millisecond), 0, "", "", nil, nil, far.OccurrenceGeneration)
	if err != nil {
		t.Fatal(err)
	}
	await(soon, 3)
}
