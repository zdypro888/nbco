package store

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDayEntryScopeIdempotencyAndDelays(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, u := mkUser(t, s, "Admin", true), mkUser(t, s, "Staff", false)
	worker, _, err := s.CreateWorker(ctx, "Worker", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	title, note := "核对导入结果", "private note"
	due := time.Now().Add(-time.Minute)
	create := DayChange{Action: "create", Source: "项目Ａ", ExternalKey: "private-key", Title: &title, Note: &note, Deadline: &due}
	if _, err := s.SaveDayEntry(ctx, worker.ID, create, ""); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make(chan int64, 6)
	for range cap(ids) {
		wg.Go(func() {
			e, err := s.SaveDayEntry(ctx, u.ID, create, "")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- e.ID
		})
	}
	wg.Wait()
	close(ids)
	e, err := s.GetDayEntry(ctx, u.ID, 0, "项目A", "private-key")
	if err != nil || e.Note != note || e.Revision != 1 {
		t.Fatal(e, err)
	}
	for id := range ids {
		if id != e.ID {
			t.Fatal(id)
		}
	}
	if _, err := s.GetDayEntry(ctx, admin.ID, e.ID, "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.GetDayEntry(ctx, admin.ID, 0, "项目A", "private-key"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	delay := DayDelay{Kind: "custom", ID: e.ID, Revision: e.Revision}
	at := time.Now().Add(time.Hour)
	delay.Until = &at
	if err := s.DelayDayItem(ctx, admin.ID, delay); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if w, err := s.Today(ctx, admin.ID, 10, 0, false); err != nil || w.Total != 0 || len(w.Sources) != 0 {
		t.Fatal(w, err)
	}
	if _, err := s.SaveDayEntry(ctx, admin.ID, create, ""); err != nil {
		t.Fatal(err)
	}
	other := create
	other.Source = "另一项"
	if _, err := s.SaveDayEntry(ctx, u.ID, other, ""); err != nil {
		t.Fatal(err)
	}
	other.Source = create.Source
	other.Note = nil
	if _, err := s.SaveDayEntry(ctx, u.ID, other, ""); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	list := func(later bool) *DailyWork {
		w, err := s.TodayForSource(ctx, u.ID, 10, 0, later, "项目Ａ")
		if err != nil || len(w.Sources) != 2 {
			t.Fatal(w, err)
		}
		data, _ := json.Marshal(w)
		if strings.Contains(string(data), "private") {
			t.Fatal(string(data))
		}
		return w
	}
	if w := list(false); w.Total != 1 || w.Overdue != 1 || w.Items[0].Kind != "custom" || w.Items[0].Action != "自建 · 项目A" {
		t.Fatal(w)
	}
	if err := s.DelayDayItem(ctx, u.ID, delay); err != nil {
		t.Fatal(err)
	}
	edit := DayChange{Action: "update", ID: e.ID, Revision: 1, Title: &title}
	if _, err := s.SaveDayEntry(ctx, admin.ID, edit, ""); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if same, err := s.SaveDayEntry(ctx, u.ID, edit, ""); err != nil || same.Revision != 1 {
		t.Fatal(same, err)
	}
	if w := list(true); w.Total != 0 || w.Later != 1 || len(w.Items) != 1 || w.Items[0].Until == nil {
		t.Fatal(w)
	}
	edit.ClearDeadline = true
	if got, err := s.SaveDayEntry(ctx, u.ID, edit, ""); err != nil || got.Deadline != nil || got.Revision != 2 || got.Note != note {
		t.Fatal(got, err)
	}
	if w := list(false); w.Total != 1 || w.Later != 0 || w.Overdue != 0 {
		t.Fatal(w)
	}
	if err := s.DelayDayItem(ctx, u.ID, delay); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE day_reminders SET remind_at=now()-interval '1 second'`)
	rows, err := s.DueDayReminders(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	if body, err := s.ClaimDayReminder(ctx, rows[0]); err != nil || body != "" {
		t.Fatal(body, err)
	}
	if _, err := s.SaveDayEntry(ctx, u.ID, edit, ""); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if got, err := s.SaveDayEntry(ctx, u.ID, DayChange{Action: "complete", Revision: 2, ID: e.ID}, ""); err != nil || got.ClosedAt == nil || got.Revision != 3 {
		t.Fatal(got, err)
	}
	if _, err := s.SaveDayEntry(ctx, u.ID, create, ""); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if got, err := s.GetDayEntry(ctx, u.ID, e.ID, "", ""); err != nil || got.ClosedAt == nil {
		t.Fatal(got, err)
	}
	if w, err := s.TodayForSource(ctx, u.ID, 10, 0, false, "项目A"); err != nil || w.Total != 0 || len(w.Sources) != 1 {
		t.Fatal(w, err)
	}
	if got, err := s.SaveDayEntry(ctx, u.ID, DayChange{Action: "reopen", Revision: 3, ID: e.ID}, ""); err != nil || got.ClosedAt != nil || got.Revision != 4 {
		t.Fatal(got, err)
	}
}

func TestDayEntryNoImplicitTransitions(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	u := mkUser(t, s, "User", false)
	name, invalid, empty := "私人待办", "一行\n两行", " "
	for _, d := range []DayChange{
		{Action: "create", Title: &name, ExternalKey: "id"},
		{Action: "create", Title: &invalid}, {Action: "create", Title: &empty},
		{Action: "update", Title: &name}, {Action: "complete", ID: 1, Revision: 1, Title: &name},
		{Action: "update", ID: 1, Revision: 1, Source: "change", Title: &name},
		{Action: "update", ID: 1, Revision: 1, ClearDeadline: true, Deadline: new(time.Now())},
	} {
		if _, err := s.SaveDayEntry(ctx, u.ID, d, ""); !errors.Is(err, ErrDayInput) {
			t.Fatal(d, err)
		}
	}
	one, err := s.SaveDayEntry(ctx, u.ID, DayChange{Action: "create", Title: &name}, "invoke")
	if err != nil || one.Source != "个人" {
		t.Fatal(one, err)
	}
	if got, err := s.SaveDayEntry(ctx, u.ID, DayChange{Action: "create", Title: &name}, "invoke"); err != nil || got.ID != one.ID {
		t.Fatal(got, err)
	}
}
