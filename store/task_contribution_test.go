package store

import (
	"errors"
	"strings"
	"testing"
)

func TestContributeTaskGuardsAndAtomicDelivery(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	manager := mkUser(t, s, "sender", true)
	member := mkUser(t, s, "member", false)
	helper := mkUser(t, s, "helper", false)
	observer := mkUser(t, s, "observer", false)
	project := mkProject(t, s, manager.ID)
	first := mkTask(t, s, project.ID, manager.ID, manager.ID, "first", nil)
	task, err := s.CreateTask(ctx, &Task{ProjectID: project.ID, AssignerID: manager.ID,
		AssigneeID: member.ID, Title: "delivery", DependsOn: []int64{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	roles := []TaskParticipantInput{{UserID: helper.ID, Role: TaskParticipantCollaborator}, {UserID: observer.ID, Role: TaskParticipantWatcher}}
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, manager.ID, roles); err != nil {
		t.Fatal(err)
	}
	attempt := func(user, revision int64, status, note string, want error) *Task {
		t.Helper()
		result, _, err := s.ContributeTask(ctx, task.ID, user, revision, status, note)
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", status, err, want)
		}
		return result
	}
	attempt(observer.ID, task.Revision, "", "forged", ErrForbidden)
	attempt(manager.ID, task.Revision, TaskDone, "forged", ErrForbidden)
	attempt(helper.ID, task.Revision, TaskInProgress, "", ErrTaskBlocked)
	attempt(member.ID, task.Revision, TaskDone, "too soon", ErrTaskBlocked)
	attempt(member.ID, task.Revision, "", "waiting", nil)
	if _, _, err = s.ContributeTask(ctx, first.ID, manager.ID, first.Revision, TaskDone, "ready"); err != nil {
		t.Fatal(err)
	}
	working := attempt(member.ID, task.Revision, TaskInProgress, "", nil)
	if working.Revision != task.Revision+1 {
		t.Fatal("failed to advance revision")
	}
	attempt(member.ID, task.Revision, TaskDone, "stale", ErrStaleTask)
	if _, _, err := s.CancelTaskAtRevision(ctx, task.ID, task.Revision, "stale", nil); !errors.Is(err, ErrStaleTask) {
		t.Fatal(err)
	}
	changed := "wrong change"
	if _, err := s.UpdateAssignedTask(ctx, task.ID, TaskContentChange{AssignerID: manager.ID, Revision: task.Revision, Description: &changed}); !errors.Is(err, ErrStaleTask) {
		t.Fatal(err)
	}
	// The progress write fails after the task UPDATE. Both changes must roll back.
	if _, _, err := s.ContributeTask(ctx, task.ID, member.ID, working.Revision, TaskDone, "invalid\x00text"); err == nil {
		t.Fatal("PostgreSQL accepted invalid text")
	}
	fresh, err := s.TaskByID(ctx, task.ID)
	if err != nil || fresh.Status != TaskInProgress || fresh.Revision != working.Revision || fresh.SubmittedBy != nil {
		t.Fatal(fresh, err)
	}
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, manager.ID, roles[1:]); err != nil {
		t.Fatal(err)
	}
	attempt(helper.ID, working.Revision, TaskDone, "removed", ErrForbidden)
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, manager.ID, roles); err != nil {
		t.Fatal(err)
	}
	submission := attempt(helper.ID, working.Revision, TaskDone, "交付了最终报告", nil)
	if submission.Status != TaskDone || submission.SubmittedBy == nil || *submission.SubmittedBy != helper.ID {
		t.Fatal(submission)
	}
	attempt(member.ID, submission.Revision, TaskInProgress, "silently reopen", ErrNotFound)
	attempt(member.ID, submission.Revision, "", "overwrite", ErrNotFound)
	progress, err := s.ProgressOf(ctx, task.ID)
	if err != nil || len(progress) != 3 || progress[2].AuthorID != helper.ID || !strings.Contains(progress[2].Content, "交付了最终报告") {
		t.Fatal(progress, err)
	}
}

func TestConcurrentDeliveryOnlyRecordsWinner(t *testing.T) {
	db, ctx := openTestStore(t), t.Context()
	sender := mkUser(t, db, "sender", true)
	actor := mkUser(t, db, "employee", false)
	task := mkTask(t, db, mkProject(t, db, sender.ID).ID, sender.ID, actor.ID, "work", nil)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, note := range []string{"first", "second"} {
		go func() {
			<-start
			_, _, err := db.ContributeTask(ctx, task.ID, actor.ID, task.Revision, TaskDone, note)
			results <- err
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, ErrStaleTask) || b != nil {
		t.Fatal(a, b)
	}
	progress, err := db.ProgressOf(ctx, task.ID)
	if err != nil || len(progress) != 1 {
		t.Fatal(progress, err)
	}
}
