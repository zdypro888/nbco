package store

import (
	"errors"
	"strings"
	"testing"
)

func TestReviewTaskNewSubmissionReopensInbox(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	boss := mkUser(t, s, "owner", false)
	worker := mkUser(t, s, "employee", false)
	reviewer := mkUser(t, s, "reviewer", false)
	project := mkProject(t, s, boss.ID)
	task := mkTask(t, s, project.ID, boss.ID, worker.ID, "design", nil)
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, boss.ID, []TaskParticipantInput{{UserID: reviewer.ID, Role: TaskParticipantReviewer}}); err != nil {
		t.Fatal(err)
	}
	inbox := func(user int64, count int, refresh bool) int64 {
		t.Helper()
		if refresh {
			if _, err := s.BuildDecisionQueue(ctx, user); err != nil {
				t.Fatal(err)
			}
		}
		items, err := s.ListDecisionItems(ctx, user, "open", 10)
		if err != nil || len(items) != count {
			t.Fatalf("user %d: open=%v, want %d: %v", user, items, count, err)
		}
		if count == 0 {
			return 0
		}
		return items[0].ID
	}
	first, _, err := s.SubmitTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := inbox(boss.ID, 1, true)
	inbox(reviewer.ID, 1, true)
	if err := s.CloseDecisionItem(ctx, id, boss.ID); err != nil {
		t.Fatal(err)
	}
	inbox(boss.ID, 0, true)
	if _, _, err := s.ReviewTask(ctx, task.ID, first.Revision, reviewer.ID, TaskOutcomeRejected, "  clarify  "); err != nil {
		t.Fatal(err)
	}
	inbox(reviewer.ID, 0, false)
	second, _, err := s.SubmitTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if id != inbox(boss.ID, 1, true) {
		t.Fatal("new submission duplicated decision identity")
	}
	inbox(reviewer.ID, 1, true)
	if _, _, err := s.ReviewTask(ctx, task.ID, first.Revision, boss.ID, TaskOutcomeAccepted, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale review: %v", err)
	}
	if _, _, err := s.ReviewTask(ctx, task.ID, second.Revision, worker.ID, TaskOutcomeAccepted, "self"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unexpected review: %v", err)
	}
	if _, _, err := s.ReviewTask(ctx, task.ID, second.Revision, reviewer.ID, TaskOutcomeAccepted, "ok"); err != nil {
		t.Fatal(err)
	}
	inbox(boss.ID, 0, false)
	inbox(reviewer.ID, 0, false)
	stats, err := s.TaskOutcomeStatsFor(ctx, worker.ID, "general")
	if err != nil || stats.Accepted != 1 || stats.Rejected != 1 {
		t.Fatalf("stats=%+v, err=%v", stats, err)
	}
	progress, err := s.ProgressOf(ctx, task.ID)
	if err != nil || len(progress) != 2 || !strings.Contains(progress[0].Content, "clarify") || !strings.Contains(progress[1].Content, "ok") {
		t.Fatalf("progress=%+v,err=%v", progress, err)
	}
}

func TestReviewTaskAllOrNothing(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	boss := mkUser(t, s, "boss", true)
	employee := mkUser(t, s, "employee", false)
	p := mkProject(t, s, boss.ID)
	task := mkTask(t, s, p.ID, boss.ID, employee.ID, "deliver", nil)
	submission, _, err := s.SubmitTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// PostgreSQL rejects a zero byte in the progress text, after the task
	// transition. Neither the status nor the revision may have changed.
	for _, outcome := range []string{TaskOutcomeAccepted, TaskOutcomeRejected} {
		if _, _, err := s.ReviewTask(ctx, task.ID, submission.Revision, boss.ID, outcome, "bad\x00note"); err == nil {
			t.Fatal("expected progress write to fail")
		}
		current, err := s.TaskByID(ctx, task.ID)
		if err != nil || current.Status != TaskDone || current.Revision != submission.Revision {
			t.Fatalf("partial review: %+v %v", current, err)
		}
	}
	results := make(chan error, 2)
	for _, outcome := range []string{TaskOutcomeAccepted, TaskOutcomeRejected} {
		go func() {
			_, _, err := s.ReviewTask(ctx, task.ID, submission.Revision, boss.ID, outcome, "decision")
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a != nil && b == nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrConflict) {
		t.Fatalf("race results: %v %v", a, b)
	}
	stats, err := s.TaskOutcomeStatsFor(ctx, employee.ID, "")
	if err != nil || stats.Total() != 1 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
	progress, err := s.ProgressOf(ctx, task.ID)
	if err != nil || len(progress) != 1 {
		t.Fatalf("progress=%v err=%v", progress, err)
	}
}

func TestDecisionQueueScopesBeforeCountingAndSkipsUnchangedWrites(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	other, owner, person := mkUser(t, s, "other", true), mkUser(t, s, "owner", false), mkUser(t, s, "person", false)
	project := mkProject(t, s, other.ID)
	mustExec(t, s, `INSERT INTO tasks(project_id,assigner_id,assignee_id,title,deadline)
	SELECT $1,$2,$3,'older '||n,now()-interval '7 days' FROM generate_series(1,51) n`, project.ID, other.ID, person.ID)
	task := mkTask(t, s, project.ID, owner.ID, person.ID, "late", nil)
	mustExec(t, s, `UPDATE tasks SET deadline=now()-interval '1 day' WHERE id=$1`, task.ID)
	for _, want := range []int{1, 0} {
		n, err := s.BuildDecisionQueue(ctx, owner.ID)
		if err != nil || n != want {
			t.Fatalf("changed %d, want %d: %v", n, want, err)
		}
	}
	check := func(kind string) {
		t.Helper()
		items, err := s.ListDecisionItems(ctx, owner.ID, "open", 50)
		if err != nil || len(items) != 1 || items[0].Kind != kind || *items[0].RefID != task.ID {
			t.Fatalf("want %s for #%d, got %#v: %v", kind, task.ID, items, err)
		}
	}
	check("overdue_task")
	if _, _, err := s.SubmitTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BuildDecisionQueue(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	check("review")
}
