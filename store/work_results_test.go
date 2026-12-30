package store

import (
	"testing"
	"time"

	"github.com/zdypro888/nbco/workerproto"
)

func TestWorkResultsScopeAndReviewWindow(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	admin := mkUser(t, s, "admin", true)
	a := mkUser(t, s, "alice", false)
	b := mkUser(t, s, "bob", false)
	project := mkProject(t, s, admin.ID)
	submit := func(id int64) *Task {
		v, _, err := s.SubmitTaskBy(ctx, id, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	review := func(id int64, decision string) {
		v := submit(id)
		if _, _, err := s.ReviewTask(ctx, id, v.Revision, admin.ID, decision, "feedback"); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(-24 * time.Hour)
	first := mkTask(t, s, project.ID, admin.ID, a.ID, "first", &deadline)
	review(first.ID, TaskOutcomeAccepted)
	// An on-time submission that waited until after the deadline for review.
	mustExec(t, s, `UPDATE tasks SET submitted_at=deadline-interval '1 hour' WHERE id=$1`, first.ID)
	prior := mkTask(t, s, project.ID, admin.ID, a.ID, "older first review", &deadline)
	review(prior.ID, TaskOutcomeRejected)
	mustExec(t, s, `UPDATE task_outcomes SET created_at=now()-interval '31 days' WHERE task_id=$1`, prior.ID)
	review(prior.ID, TaskOutcomeAccepted)
	revised := mkTask(t, s, project.ID, admin.ID, a.ID, "repeated revisions", &deadline)
	review(revised.ID, TaskOutcomeRejected)
	review(revised.ID, TaskOutcomeRejected)
	review(revised.ID, TaskOutcomeAccepted)
	mustExec(t, s, `UPDATE tasks SET submitted_at=NULL WHERE id=$1`, revised.ID)
	submit(mkTask(t, s, project.ID, admin.ID, a.ID, "awaiting", nil).ID)
	mkTask(t, s, project.ID, admin.ID, a.ID, "overdue", &deadline)
	submit(mkTask(t, s, project.ID, a.ID, a.ID, "own", nil).ID)
	mkTask(t, s, project.ID, admin.ID, b.ID, "other", nil)
	ids := []int64{a.ID, b.ID}
	self, err := s.WorkResults(ctx, a.ID, ids, 30)
	if err != nil || len(self) != 1 {
		t.Fatal("visibility", self, err)
	}
	row := self[0]
	if row.UserID != a.ID || row.Accepted != 3 || row.Returned != 1 || row.FirstReviewed != 2 || row.FirstPassed != 1 || row.Timed != 2 || row.OnTime != 1 || row.MissingSubmission != 1 || row.PendingReview != 1 || row.Open != 1 || row.Overdue != 1 || row.SelfClosed != 1 {
		t.Fatalf("self=%+v", row)
	}
	all, err := s.WorkResults(ctx, admin.ID, ids, 90)
	if err != nil || len(all) != 2 || all[0].FirstReviewed != 3 || all[0].Returned != 2 || all[1].Open != 1 || all[1].FirstReviewed != 0 {
		t.Fatal(all, err)
	}
	stats, err := s.StatsOfAssignee(ctx, a.ID)
	if err != nil || stats.AcceptedOnTime != 1 || stats.AcceptedWithDeadline != 2 || stats.MissingSubmission != 1 {
		t.Fatal(stats, err)
	}
	if _, err := s.WorkResults(ctx, admin.ID, ids, 91); err == nil {
		t.Fatal("accepted oversized window")
	}
}

func TestWorkResultsSeparateWorkerJobs(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	admin := mkUser(t, s, "admin", true)
	worker, _, err := s.CreateWorker(ctx, "helper", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	finish := func(outcome workerproto.Outcome) {
		job, err := s.ClaimNextWorkerRun(ctx, worker.ID)
		if err != nil || job == nil {
			t.Fatal(err)
		}
		if _, _, _, _, err := s.CompleteWorkerRun(ctx, job.ID, worker.ID, job.ClaimID, "done", "", outcome, nil, testWorkerFinalization(job.ClaimID, "done")); err != nil {
			t.Fatal(err)
		}
	}
	mkTask(t, s, mkProject(t, s, admin.ID).ID, admin.ID, worker.ID, "task", nil)
	finish(workerproto.OutcomeSucceeded)
	for _, outcome := range []workerproto.Outcome{workerproto.OutcomeSucceeded, workerproto.OutcomeFailed} {
		if _, err := s.CreateWorkerRun(ctx, WorkerRunSpec{WorkerID: worker.ID, RequestedBy: admin.ID, Executor: workerproto.ExecutorAgent, Title: "ad hoc", Goal: "verify"}); err != nil {
			t.Fatal(err)
		}
		finish(outcome)
	}
	ids := []int64{worker.ID, admin.ID}
	rows, err := s.WorkResults(ctx, admin.ID, ids, 7)
	if err != nil || len(rows) != 2 || rows[0].IndependentJobs != 1 || rows[1].IndependentJobs != 1 || rows[1].PendingReview != 1 || rows[1].Accepted != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := s.WorkResults(ctx, worker.ID, ids, 7); err != nil || len(rows) != 0 {
		t.Fatal("worker could view aggregates", rows, err)
	}
}
