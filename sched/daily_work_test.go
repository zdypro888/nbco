package sched

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
)

func TestDailyReportsAndBlockedNoticesSurviveRestart(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	user := func(name string, admin bool) *store.User {
		t.Helper()
		u, err := db.CreateUser(ctx, name, admin, store.Identity{Provider: "test", ExternalID: name})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	boss, alice, bob, reviewer := user("boss", true), user("alice", false), user("bob", false), user("reviewer", false)
	p, err := db.CreateProject(ctx, "launch", "", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string, who int64, due *time.Time, deps ...int64) *store.Task {
		t.Helper()
		task, err := db.CreateTask(ctx, &store.Task{ProjectID: p.ID, AssignerID: boss.ID, AssigneeID: who, Title: name, Deadline: due, DependsOn: deps})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	before := create("confidential", bob.ID, nil)
	if _, err := db.ReplaceTaskParticipants(ctx, before.ID, boss.ID, []store.TaskParticipantInput{{UserID: reviewer.ID, Role: store.TaskParticipantReviewer}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SubmitTask(ctx, before.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	past, soon := now.Add(-time.Hour), now.Add(time.Hour)
	create("blocked overdue", alice.ID, &past, before.ID)
	create("blocked soon", alice.ID, &soon, before.ID)

	var mu sync.Mutex
	received := map[int64][]string{}
	out := notify.Func(func(ctx context.Context, id int64, text string) error {
		mu.Lock()
		defer mu.Unlock()
		if notify.DeliveryKey(ctx) == "" {
			t.Error("missing durable key")
		}
		received[id] = append(received[id], text)
		return nil
	})
	// Keep this test away from a calendar rollover on any CI host.
	zone := time.FixedZone("business", (12-now.Hour())*3600)
	newScheduler := func() *Scheduler { return New(db, out, nil, nil, "test", zone, 0, 1) }
	s := newScheduler()
	// No available slot must not consume an attempt for any recipient.
	s.sendPool = newPool(1)
	s.sendPool.sem <- struct{}{}
	s.maybeDailySummary(ctx)
	<-s.sendPool.sem
	var claimed int
	if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM automation_runs").Scan(&claimed); err != nil || claimed != 0 {
		t.Fatalf("saturated pool: claimed=%d err=%v", claimed, err)
	}
	s = newScheduler()
	s.SetWorkspaceURL("https://workspace.example")
	s.maybeDailySummary(ctx)
	s.sendPool.wait()
	if len(received[alice.ID]) != 1 || !strings.Contains(received[alice.ID][0], "前置阻塞 2") ||
		strings.Contains(received[alice.ID][0], "confidential") || len(received[bob.ID]) != 0 ||
		len(received[reviewer.ID]) != 1 || !strings.Contains(received[reviewer.ID][0], "待你验收") ||
		len(received[boss.ID]) != 1 || !strings.Contains(received[boss.ID][0], "全局概览") ||
		strings.Count(received[boss.ID][0], "confidential") != 1 || !strings.Contains(received[boss.ID][0], "https://workspace.example/?view=tasks&task=") {
		t.Fatalf("wrong personal reports: %v", received)
	}
	for range 2 {
		s = newScheduler()
		s.deadlinePass(ctx, now)
		s.maybeDailySummary(ctx)
		s.sendPool.wait()
	}
	if len(received[alice.ID]) != 3 || len(received[boss.ID]) != 2 || len(received[reviewer.ID]) != 1 || len(received[bob.ID]) != 0 {
		t.Fatalf("missing or repeated reports: %v", received)
	}
	for _, id := range []int64{alice.ID, boss.ID} {
		for _, msg := range received[id][1:] {
			if !strings.Contains(msg, "1 项前置任务未通过验收") || strings.Contains(msg, "confidential") {
				t.Fatalf("deadline was missing context or disclosed another task: %s", msg)
			}
		}
	}
}

// This benchmarks the periodic check after all 100 daily reports have been
// handled. Fixture creation, startup and notification transport are excluded.
func BenchmarkDailySummarySettled(b *testing.B) {
	ctx, db := b.Context(), openSchedulerTestStore(b)
	now := time.Now().UTC()
	zone := time.FixedZone("business", (12-now.Hour())*3600)
	today := now.In(zone).Format("2006-01-02")
	if _, err := db.Pool().Exec(ctx, `WITH roster AS (
		INSERT INTO users(name,is_superadmin) SELECT 'member '||i, i=1 FROM generate_series(1,100) i RETURNING id
	) INSERT INTO automation_runs(automation_key, occurrence_key, subject_id, status, completed_at)
		SELECT $1,$2,id,'done',now() FROM roster`, kvDailySummary, today); err != nil {
		b.Fatal(err)
	}
	s := New(db, nil, nil, nil, "test", zone, 0, 1)
	s.maybeDailySummary(ctx)
	s.sendPool.wait()
	b.ReportAllocs()
	for b.Loop() {
		s.maybeDailySummary(ctx)
		s.sendPool.wait()
	}
}
