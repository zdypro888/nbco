package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/zdypro888/nbco/workerproto"
)

func TestWorkerEventTargetUsesFinalizationAndSubmission(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss := mkUser(t, s, "owner", true)
	worker, _, err := s.CreateWorker(ctx, "operator", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	project := mkProject(t, s, boss.ID)
	for _, example := range []string{"direct", "auto", "review"} {
		t.Run(example, func(t *testing.T) {
			if example == "direct" {
				if _, err := s.CreateWorkerRun(ctx, WorkerRunSpec{WorkerID: worker.ID, RequestedBy: boss.ID, Executor: workerproto.ExecutorAgent, Title: "ad hoc", Goal: "verify"}); err != nil {
					t.Fatal(err)
				}
			} else {
				owner := boss.ID
				if example == "auto" {
					owner = worker.ID
				}
				mkTask(t, s, project.ID, owner, worker.ID, "submit", nil)
			}
			run, err := s.ClaimNextWorkerRun(ctx, worker.ID)
			if err != nil || run == nil {
				t.Fatalf("claim: %+v %v", run, err)
			}
			fin := WorkerRunFinalization{ID: "job:42:done", Hash: "test"}
			_, task, _, _, err := s.CompleteWorkerRun(ctx, run.ID, worker.ID, run.ClaimID, "ok", "", workerproto.OutcomeSucceeded, nil, fin)
			if err != nil {
				t.Fatal(err)
			}
			key := fmt.Sprintf("worker-run:%d:finalization:%s:completed", run.ID, fin.ID)
			check := func(label string, expected ReviewTarget) {
				t.Helper()
				got, err := s.EventReviewTarget(ctx, &Event{Kind: label, SourceKey: key})
				if err != nil || got != expected {
					t.Fatalf("kind=%q got=%+v want=%+v error=%v", label, got, expected, err)
				}
			}
			if example != "review" {
				if example == "auto" && task.Status != TaskAccepted {
					t.Fatal("expected automatic acceptance")
				}
				check("任务提交待验收", ReviewTarget{})
				return
			}
			expected := ReviewTarget{TaskID: task.ID, Revision: task.Revision}
			check("localized", expected)
			if _, _, err := s.ReviewTask(ctx, task.ID, task.Revision, boss.ID, TaskOutcomeAccepted, "ok"); err != nil {
				t.Fatal(err)
			}
			check("archived", expected)
			if active, err := s.ReviewIsCurrent(ctx, expected, boss.ID); err != nil || active {
				t.Fatalf("obsolete review: %v %v", active, err)
			}
			missing := fmt.Sprintf("worker-run:%d:finalization:other:completed", run.ID)
			if _, err := s.EventReviewTarget(ctx, &Event{SourceKey: missing}); !errors.Is(err, ErrNotFound) {
				t.Fatalf("unverified finalization: %v", err)
			}
		})
	}
}
