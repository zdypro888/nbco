package store

import (
	"errors"
	"testing"
	"time"
)

func TestTaskWaitsKeepReviewSegmentsAndActors(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, a, b := mkUser(t, s, "Lead", true), mkUser(t, s, "执行", false), mkUser(t, s, "验收", false)
	p := mkProject(t, s, admin.ID)
	input := mkTask(t, s, p.ID, admin.ID, a.ID, "补资料", nil)
	job := mkTask(t, s, p.ID, admin.ID, a.ID, "月报", nil)
	if _, err := s.ReplaceTaskParticipants(ctx, job.ID, admin.ID, []TaskParticipantInput{{UserID: b.ID, Role: TaskParticipantReviewer}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TaskWaits(ctx, a.ID, 7, 1, 0); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	get := func() *WaitReport {
		t.Helper()
		r, err := s.TaskWaits(ctx, admin.ID, 7, 20, 0)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	mustExec(t, s, "UPDATE tasks SET status='awaiting_input' WHERE id=$1", input.ID)
	mustExec(t, s, `UPDATE task_flow_spans SET started_at=now()-interval '9 days' WHERE task_id=$1 AND ended_at is null`, input.ID)
	mustExec(t, s, `UPDATE tasks SET title='新标题',updated_at=now() WHERE id=$1`, input.ID)
	submit := func() *Task {
		t.Helper()
		j, _, err := s.SubmitTask(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	j := submit()
	r := get()
	if r.Total != 2 || r.Stages[0].Seconds != 7*86400 || r.Stages[0].Longest == nil || *r.Stages[0].Longest.Seconds < 9*86400 || r.Items[0].NextAction() != "Lead 补充信息" || r.Items[1].NextAction() != "Lead、验收 验收" {
		t.Fatalf("%+v %+v", r, r.Items)
	}
	if _, _, err := s.ReviewTask(ctx, j.ID, j.Revision, b.ID, TaskOutcomeRejected, "重新核对来源"); err != nil {
		t.Fatal(err)
	}
	j = submit()
	r = get()
	if r.Stages[2].Ended != 1 || r.Stages[2].Open != 1 || r.Items[1].Returns != 1 || r.Items[1].Since == nil {
		t.Fatal(r)
	}
	if _, _, err := s.ReviewTask(ctx, j.ID, j.Revision, b.ID, TaskOutcomeAccepted, "可以"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "UPDATE task_flow_spans SET partial=true WHERE task_id=$1 AND ended_at IS NULL", input.ID)
	r = get()
	if r.Stages[2].Ended != 2 || r.Stages[2].Open != 0 || r.Total != 1 || r.Stages[0].Unknown != 1 || r.Items[0].Since != nil || r.Stages[0].Longest != nil {
		t.Fatal(r)
	}
	if r, err := s.TaskWaits(ctx, admin.ID, 7, 1, 100); err != nil || len(r.Items) != 0 || r.Total != 1 {
		t.Fatal(r, err)
	}
}

func TestTaskWaitsMergeConcurrentPrerequisites(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, a, b := mkUser(t, s, "负责人", true), mkUser(t, s, "会计", false), mkUser(t, s, "同事", false)
	p := mkProject(t, s, admin.ID)
	x, y := mkTask(t, s, p.ID, admin.ID, a.ID, "凭据", nil), mkTask(t, s, p.ID, admin.ID, b.ID, "来源", nil)
	z, err := s.CreateTask(ctx, &Task{ProjectID: p.ID, AssignerID: admin.ID, AssigneeID: b.ID, Title: "交付", DependsOn: []int64{x.ID, y.ID}})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE task_flow_spans SET started_at=now()-interval '2 hours' WHERE task_id=ANY($1)`, []int64{x.ID, y.ID, z.ID})
	get := func() *WaitReport {
		t.Helper()
		r, err := s.TaskWaits(ctx, admin.ID, 7, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := get()
	if r.Total != 1 || r.Items[0].Blocking != 2 || r.Stages[1].Seconds < 7200 || r.Stages[1].Seconds > 7210 {
		t.Fatal(r)
	}
	since := *r.Items[0].Since
	ready := func(id int64) *Task {
		t.Helper()
		j, _, err := s.SubmitTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	accept := func(j *Task) {
		t.Helper()
		if _, _, err := s.ReviewTask(ctx, j.ID, j.Revision, admin.ID, TaskOutcomeAccepted, ""); err != nil {
			t.Fatal(err)
		}
	}
	j := ready(x.ID)
	r = get()
	if r.Total != 2 || r.Items[1].Affected != 1 || r.Items[1].Downstream[0].ID != z.ID || r.Items[0].NextAction() != "负责人 验收" {
		t.Fatal(r)
	}
	accept(j)
	r = get()
	if r.Total != 1 || !r.Items[0].Since.Equal(since) || r.Items[0].Blocking != 1 || r.Items[0].NextAction() != "同事 提交交付" {
		t.Fatal(r)
	}
	accept(ready(y.ID))
	r = get()
	if r.Total != 0 || r.Stages[1].Ended != 1 || r.Stages[1].Seconds > int64((2*time.Hour+10*time.Second)/time.Second) {
		t.Fatal(r)
	}
}

func TestDailyTaskWaitsSkipOnlyCurrentReviewAndPersonalDelays(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, other, u := mkUser(t, s, "owner", true), mkUser(t, s, "other", true), mkUser(t, s, "u", false)
	p := mkProject(t, s, admin.ID)
	submit := func(a *User, title string) *Task {
		item := mkTask(t, s, p.ID, a.ID, u.ID, title, nil)
		result, _, err := s.SubmitTask(ctx, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	mine := submit(admin, "mine")
	theirs := submit(other, "theirs")
	day, err := s.DailyWorkFor(ctx, admin.ID, 10)
	if err != nil || day.Total != 1 || day.Items[0].ID != mine.ID {
		t.Fatal(day, err)
	}
	check := func(shown []DailyWorkItem, id int64, total int) {
		t.Helper()
		w, err := s.DailyTaskWaits(ctx, admin.ID, shown, 1)
		if err != nil || w.Total != total || w.Stages[2].Open != 2 || len(w.Items) != 1 || w.Items[0].ID != id {
			t.Fatal(w, err)
		}
	}
	check(day.Items, theirs.ID, 1)
	stale := day.Items[0]
	stale.Revision--
	check([]DailyWorkItem{stale}, mine.ID, 2)
	stale = day.Items[0]
	stale.Kind = "custom"
	check([]DailyWorkItem{stale}, mine.ID, 2)
	until := time.Now().Add(time.Hour)
	if err := s.DelayDayItem(ctx, admin.ID, DayDelay{ID: mine.ID, Kind: "task", Revision: day.Items[0].Revision, Until: &until}); err != nil {
		t.Fatal(err)
	}
	check(nil, theirs.ID, 1)
	if all, err := s.TaskWaits(ctx, admin.ID, 7, 5, 0); err != nil || all.Total != 2 || all.Items[0].Revision != day.Items[0].Revision {
		t.Fatal(all, err)
	}
	if all, err := s.DailyTaskWaits(ctx, other.ID, nil, 5); err != nil || all.Total != 2 {
		t.Fatal(all, err)
	}
	if _, err := s.DailyTaskWaits(ctx, u.ID, nil, 3); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
}
