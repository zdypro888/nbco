package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
)

func drainReviewEvents(t *testing.T, db *store.Store, bus *events.Bus, want int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); bus.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		var total, handled int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE status='done') FROM events`).Scan(&total, &handled); err != nil {
			t.Fatal(err)
		}
		if total == want && handled == total {
			return
		}
		if total > want || time.Now().After(deadline) {
			t.Fatalf("handled %d/%d, want %d events", handled, total, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWorkerReviewNotifications(t *testing.T) {
	db, boss, reviewer := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	worker, _, err := db.CreateWorker(ctx, "assistant", boss.ID)
	must(err)
	owner, peer, actor := newTeamClient(t, db, boss), newTeamClient(t, db, reviewer), newTeamClient(t, db, worker)
	bus := events.New(db, nil, notify.NewHubWithInbox(db, ""), Channel, 5)
	actor.h = (&Server{store: db, bus: bus}).Handler()
	project, err := db.CreateProject(ctx, "delivery", "", boss.ID)
	must(err)
	for i, assigner := range []int64{boss.ID, worker.ID} {
		task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssignerID: assigner, AssigneeID: worker.ID, Title: fmt.Sprintf("deliverable %d", i)})
		must(err)
		_, err = db.ReplaceTaskParticipants(ctx, task.ID, boss.ID, []store.TaskParticipantInput{{UserID: reviewer.ID, Role: store.TaskParticipantReviewer}})
		must(err)
		run, err := db.ClaimNextWorkerRun(ctx, worker.ID)
		must(err)
		if run == nil || run.TaskID == nil || *run.TaskID != task.ID {
			t.Fatal("worker run unavailable")
		}
		payload := fmt.Sprintf(`{"run_id":%d,"claim_id":%q,"finalization_id":"job:%d","summary":"完成","outcome":"succeeded"}`, run.ID, run.ClaimID, i)
		actor.request("POST", "/api/worker/submit", payload, "", 200)
		if replay := actor.request("POST", "/api/worker/submit", payload, "", 200); !strings.Contains(replay, `"replayed":true`) {
			t.Fatal("submission not replayed")
		}
		// Presentation text can be localized after enqueue. The occurrence
		// still owns its original revision and reviewer list.
		if _, err := db.Pool().Exec(ctx, `UPDATE events SET kind='Review requested',detail='Localized' WHERE status='pending'`); err != nil {
			t.Fatal(err)
		}
		drainReviewEvents(t, db, bus, 2+i)
		if got := owner.inbox(""); len(got.Messages) != 1 {
			t.Fatalf("wrong owner deliveries %+v", got)
		}
		got := peer.inbox("")
		if len(got.Messages) != i+1 || got.Messages[0].TaskID != task.ID || got.Messages[0].Superseded || got.Messages[0].EventAt == nil {
			t.Fatalf("reviewer missed worker task %+v", got)
		}
		done, err := db.TaskByID(ctx, task.ID)
		must(err)
		_, _, err = db.ReviewTask(ctx, task.ID, done.Revision, reviewer.ID, store.TaskOutcomeAccepted, "通过")
		must(err)
		replay := actor.request("POST", "/api/worker/submit", payload, "", 200)
		if !strings.Contains(replay, `"replayed":true`) {
			t.Fatal("late retry was not acknowledged")
		}
		var count int
		must(db.Pool().QueryRow(ctx, "SELECT count(*) FROM events").Scan(&count))
		if count != 2+i {
			t.Fatalf("late retry emitted new notifications: %d", count)
		}
		if !peer.inbox("").Messages[0].Superseded {
			t.Fatal("actionable reminder remained after acceptance")
		}
	}
}

func TestReviewNotificationDropsStaleSubmissions(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	project, err := db.CreateProject(ctx, "release", "", boss.ID)
	must(err)
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssignerID: boss.ID, AssigneeID: member.ID, Title: "review"})
	must(err)
	first, _, err := db.SubmitTaskBy(ctx, task.ID, member.ID)
	must(err)
	bus := events.New(db, nil, notify.NewHubWithInbox(db, ""), Channel, 6)
	if !bus.EnqueueRequiredOnce(store.TaskReviewEventKey(task.ID, first.Revision), "任务提交待验收", boss.ID, "first") {
		t.Fatal("first enqueue failed")
	}
	_, err = db.RejectTask(ctx, task.ID, boss.ID, "返工")
	must(err)
	revised, _, err := db.SubmitTaskBy(ctx, task.ID, member.ID)
	must(err)
	key := store.TaskReviewEventKey(task.ID, revised.Revision)
	for _, recipient := range []int64{boss.ID, member.ID} {
		if !bus.EnqueueRequiredOnce(key, "任务提交待验收", recipient, "updated") {
			t.Fatal("enqueue failed")
		}
	}
	id, _, err := db.EnqueueEventWithPolicy(ctx, "任务提交待验收", boss.ID, "older", true, 0)
	must(err)
	_, err = db.Pool().Exec(ctx, `UPDATE events SET created_at=now()-interval '1 hour' WHERE id=$1`, id)
	must(err)
	drainReviewEvents(t, db, bus, 4)
	if got := user.inbox(""); len(got.Messages) != 0 {
		t.Fatal("non-reviewer received an actionable prompt")
	}
	all := admin.inbox("")
	if len(all.Messages) != 2 {
		t.Fatalf("unexpected deliveries %+v", all)
	}
	for _, msg := range all.Messages {
		if msg.EventAt == nil || msg.Superseded {
			t.Fatal(msg)
		}
		switch {
		case strings.Contains(msg.Text, "older"):
			if msg.TaskID != 0 || msg.CreatedAt.Sub(*msg.EventAt) < time.Minute*55 {
				t.Fatal("legacy delivery lost its timestamp")
			}
		case strings.Contains(msg.Text, "updated"):
			if msg.TaskID != task.ID {
				t.Fatal("missing link")
			}
		default:
			t.Fatal("stale reminder sent")
		}
	}
	var stale int
	must(db.Pool().QueryRow(ctx, `SELECT count(*) FROM events WHERE outcome='superseded'`).Scan(&stale))
	if stale != 2 {
		t.Fatalf("stale count %d", stale)
	}
}
