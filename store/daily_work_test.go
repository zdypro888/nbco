package store

import (
	"testing"
	"time"
)

func TestDailyWorkCoversActionableRolesBeforeLimiting(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	boss := mkUser(t, s, "owner", true)
	alice, bob := mkUser(t, s, "Alice", false), mkUser(t, s, "Bob", false)
	p := mkProject(t, s, boss.ID)
	// Many older tasks without deadlines must not bury the urgent items.
	mustExec(t, s, `INSERT INTO tasks(project_id,assigner_id,assignee_id,title)
		SELECT $1,$2,$3,'work '||n FROM generate_series(1,24) n`, p.ID, boss.ID, alice.ID)
	late := time.Now().Add(-time.Hour)
	urgent := mkTask(t, s, p.ID, boss.ID, bob.ID, "shared", &late)
	review := mkTask(t, s, p.ID, boss.ID, bob.ID, "submission", &late)
	watching := mkTask(t, s, p.ID, boss.ID, bob.ID, "watch only", &late)
	for _, item := range []struct {
		task *Task
		role string
	}{
		{urgent, TaskParticipantCollaborator}, {review, TaskParticipantReviewer}, {watching, TaskParticipantWatcher},
	} {
		if _, err := s.ReplaceTaskParticipants(ctx, item.task.ID, boss.ID, []TaskParticipantInput{{UserID: alice.ID, Role: item.role}}); err != nil {
			t.Fatal(err)
		}
	}
	submitted, _, err := s.SubmitTask(ctx, review.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := mkTask(t, s, p.ID, alice.ID, bob.ID, "missing source", nil)
	mustExec(t, s, "UPDATE tasks SET status='awaiting_input' WHERE id=$1", input.ID)
	blocked, err := s.CreateTask(ctx, &Task{ProjectID: p.ID, AssignerID: boss.ID, AssigneeID: alice.ID, Title: "wait", Deadline: &late, DependsOn: []int64{watching.ID}})
	if err != nil {
		t.Fatal(err)
	}
	work, err := s.DailyWorkFor(ctx, alice.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if work.Total != 28 || work.Input != 1 || work.Review != 1 || work.Overdue != 2 || work.Blocked != 1 ||
		len(work.Items) != 3 || work.Items[0].ID != input.ID || work.Items[1].ID != review.ID || work.Items[2].ID != urgent.ID {
		t.Fatalf("unexpected brief: %+v", work)
	}
	all, err := s.DailyWorkFor(ctx, alice.ID, 50)
	if err != nil || len(all.Items) != 28 || all.Items[27].ID != blocked.ID || all.Items[27].Remaining != 1 {
		t.Fatalf("blocked and private items: %+v %v", all, err)
	}
	if _, err := s.BuildDecisionQueue(ctx, alice.ID); err != nil {
		t.Fatal(err)
	}
	decisions, err := s.ListDecisionItems(ctx, alice.ID, "open", 10)
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions: %+v %v", decisions, err)
	}
	if err := s.CloseDecisionItem(ctx, decisions[0].ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if w, err := s.DailyWorkFor(ctx, alice.ID, 5); err != nil || w.Total != 27 || w.Review != 0 {
		t.Fatalf("dismissed: %+v %v", w, err)
	}
	if _, _, err := s.ReviewTask(ctx, review.ID, submitted.Revision, boss.ID, TaskOutcomeRejected, "redo"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SubmitTask(ctx, review.ID); err != nil {
		t.Fatal(err)
	}
	if w, err := s.DailyWorkFor(ctx, alice.ID, 5); err != nil || w.Total != 28 || w.Review != 1 {
		t.Fatalf("resubmission: %+v %v", w, err)
	}
}

func TestNudgesWaitForAllPrerequisitesAndQuietPeriod(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	boss, alice := mkUser(t, s, "owner", true), mkUser(t, s, "Alice", false)
	p := mkProject(t, s, boss.ID)
	now := time.Now().UTC()
	past := now.Add(-72 * time.Hour)
	pre := mkTask(t, s, p.ID, boss.ID, alice.ID, "prep", nil)
	downstream, err := s.CreateTask(ctx, &Task{ProjectID: p.ID, AssignerID: boss.ID, AssigneeID: alice.ID, Title: "next", Deadline: &past, DependsOn: []int64{pre.ID}})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "UPDATE tasks SET overdue_notified_at=$1 WHERE id=$2", past, downstream.ID)
	check := func(at time.Time, want int) {
		t.Helper()
		items, err := s.DueNudges(ctx, at, 48*time.Hour)
		if err != nil || len(items) != want || (want > 0 && items[0].ID != downstream.ID) {
			t.Fatalf("nudges=%v err=%v want %d", items, err, want)
		}
	}
	check(now, 0)
	if _, _, err := s.SubmitTask(ctx, pre.ID); err != nil {
		t.Fatal(err)
	}
	check(now.Add(60*time.Hour), 0)
	if _, _, err := s.AcceptTask(ctx, pre.ID); err != nil {
		t.Fatal(err)
	}
	check(now.Add(47*time.Hour), 0)
	check(now.Add(49*time.Hour), 1)
}

func TestDueReportUsersHonorsLeaseAndRetry(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	boss, alice := mkUser(t, s, "owner", true), mkUser(t, s, "Alice", false)
	off := mkUser(t, s, "disabled", false)
	mustExec(t, s, "UPDATE users SET status='disabled' WHERE id=$1", off.ID)
	if _, _, err := s.CreateWorker(ctx, "worker", boss.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	check := func(at time.Time, admins bool, want ...int64) {
		t.Helper()
		users, err := s.DueReportUsers(ctx, "report", "today", at, admins)
		if err != nil || len(users) != len(want) {
			t.Fatalf("users=%+v err=%v want %v", users, err, want)
		}
		for i, id := range want {
			if users[i].ID != id {
				t.Fatalf("user #%d want #%d", users[i].ID, id)
			}
		}
	}
	check(now, true, boss.ID)
	check(now, false, boss.ID, alice.ID)
	run, err := s.ClaimAutomationRunUntil(ctx, "report", "today", boss.ID, now, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	check(now, false, alice.ID)
	check(now.Add(11*time.Minute), false, boss.ID, alice.ID)
	if err := s.CompleteAutomationRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	run, err = s.ClaimAutomationRunUntil(ctx, "report", "today", alice.ID, now, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RetryAutomationRun(ctx, run, "test retry"); err != nil {
		t.Fatal(err)
	}
	check(now, false)
	check(now.Add(2*time.Hour), false, alice.ID)
	mustExec(t, s, "UPDATE automation_runs SET status='failed',outcome='uncertain' WHERE subject_id=$1", alice.ID)
	check(now.Add(2*time.Hour), false)
	newMember := mkUser(t, s, "newbie", false)
	check(now.Add(2*time.Hour), false, newMember.ID)
}
