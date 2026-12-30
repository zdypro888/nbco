package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTodayCrossMonthPrivacyAndLiveSources(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, u, other := mkUser(t, s, "Lead", true), mkUser(t, s, "Owner", false), mkUser(t, s, "Other", false)
	p := mkProject(t, s, admin.ID)
	task := mkTask(t, s, p.ID, u.ID, other.ID, "验收交付", nil)
	if _, _, err := s.SubmitTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO material_cases(owner_id,source,source_ref,title,status,task_id)
 VALUES($1,'file','1','补齐文件','needs_input',NULL),($1,'file','2','已经有任务','needs_input',$2)`, u.ID, task.ID)
	in := expenseData("2026-11-28", 1, 4000)
	in.Source = "receipt"
	in.FileID = testExpenseProof(t, s, u.ID, "private")
	today := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	e, err := s.RecordExpense(ctx, u.ID, in, today)
	if err != nil {
		t.Fatal(err)
	}
	get := func(id int64, limit, off int, later bool) *DailyWork {
		t.Helper()
		w, err := s.Today(ctx, id, limit, off, later)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if w := get(u.ID, 1, 0, false); w.Total != 3 || w.Review != 1 || len(w.Items) != 1 {
		t.Fatal(w)
	}
	if w := get(u.ID, 5, 10, false); w.Total != 3 || len(w.Items) != 0 {
		t.Fatal(w)
	}
	var item, material DailyWorkItem
	for _, i := range get(u.ID, 5, 0, false).Items {
		if i.Kind == "material" {
			material = i
		}
		if i.Kind == "expense" {
			item = i
		}
	}
	if item.Month != "2026-11" || item.ID != e.ID || item.Team || strings.Contains(item.Title, "40.00") {
		t.Fatal(item)
	}
	if w := get(admin.ID, 10, 0, false); w.Total != 0 {
		t.Fatal(w)
	}
	if err = s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: other.ID, Action: "review_expenses", Target: "_all", GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	if w := get(other.ID, 5, 0, false); w.Total != 1 || len(w.Items) != 1 || !w.Items[0].Team {
		t.Fatal(w)
	}
	until := time.Now().Add(time.Hour)
	d := DayDelay{Kind: item.Kind, ID: e.ID, Revision: item.Revision, Until: &until}
	if err = s.DelayDayItem(ctx, admin.ID, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = s.DelayDayItem(ctx, u.ID, d); err != nil {
		t.Fatal(err)
	}
	if w := get(u.ID, 5, 0, true); w.Total != 2 || w.Later != 1 || len(w.Items) != 1 || w.Items[0].Until == nil {
		t.Fatal(w)
	}
	if w := get(other.ID, 5, 0, false); w.Later != 0 || w.Total != 1 {
		t.Fatal(w)
	}
	if _, err = s.ReviewExpense(ctx, other.ID, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: "return", Reason: "请补说明"}, today); err != nil {
		t.Fatal(err)
	}
	if err = s.DelayDayItem(ctx, u.ID, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if w := get(u.ID, 5, 0, false); w.Later != 0 || w.Total != 3 {
		t.Fatal(w)
	}
	if w := get(other.ID, 5, 0, false); w.Total != 0 {
		t.Fatal(w)
	}
	if m, err := s.DayMaterial(ctx, u.ID, material.ID); err != nil || m.UpdatedAt.UnixMicro() != material.Revision {
		t.Fatal(m, err)
	}
	if _, err := s.DayMaterial(ctx, admin.ID, material.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = s.CompleteDayMaterial(ctx, other.ID, material.ID, material.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = s.CompleteDayMaterial(ctx, u.ID, material.ID, material.Revision); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteDayMaterial(ctx, u.ID, material.ID, material.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if w := get(u.ID, 10, 0, false); w.Total != 2 {
		t.Fatal(w)
	}
	mustExec(t, s, "UPDATE day_reminders SET remind_at=now()-interval '1 second'")
	due, err := s.DueDayReminders(ctx)
	if err != nil || len(due) != 1 {
		t.Fatal(due, err)
	}
	if body, err := s.ClaimDayReminder(ctx, due[0]); err != nil || body != "" {
		t.Fatal(body, err)
	}
	if due, err := s.DueDayReminders(ctx); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
}

func TestDayReminderLeaseAndFollowupReview(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin := mkUser(t, s, "监控人", true)
	event, err := s.UpsertWorkEvidence(ctx, followupFixture(t, s, admin))
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Today(ctx, admin.ID, 10, 0, false)
	if err != nil || w.Total != 1 || w.Items[0].Kind != "followup" {
		t.Fatal(w, err)
	}
	until := time.Now().Add(time.Hour)
	delay := DayDelay{Kind: "followup", ID: event.ID, Revision: w.Items[0].Revision, Until: &until}
	due := func() DueDayReminder {
		t.Helper()
		if err = s.DelayDayItem(ctx, admin.ID, delay); err != nil {
			t.Fatal(err)
		}
		mustExec(t, s, "UPDATE day_reminders SET remind_at=now()-interval '1 second'")
		rows, err := s.DueDayReminders(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0]
	}
	r := due()
	if body, err := s.ClaimDayReminder(ctx, r); err != nil || !strings.Contains(body, "待确认") || strings.Contains(body, "不能复制") {
		t.Fatal(body, err)
	}
	if _, err := s.ClaimDayReminder(ctx, r); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	next := due()
	if next.ID == r.ID {
		t.Fatal("old delivery id reused")
	}
	if err = s.FinishDayReminder(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.ReviewTelegramFollowup(ctx, admin.ID, event.ID, TelegramFollowupReview{Action: "ignore"}); err != nil {
		t.Fatal(err)
	}
	if body, err := s.ClaimDayReminder(ctx, next); err != nil || body != "" {
		t.Fatal(body, err)
	}
	if w, err := s.Today(ctx, admin.ID, 10, 0, false); err != nil || w.Total != 0 || w.Later != 0 {
		t.Fatal(w, err)
	}
}
