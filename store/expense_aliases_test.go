package store

import (
	"errors"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
)

func TestExpenseAliasOptInExactAndReversible(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, u := mkUser(t, s, "Admin", true), mkUser(t, s, "User", false)
	today := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	add := func(actor int64, day, spec string) ledger.Entry {
		t.Helper()
		in := expenseData(day, 2, 2000)
		in.Draft.Items[0].Spec = spec
		e, err := s.RecordExpense(ctx, actor, in, today)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	first := add(u.ID, "2026-12-01", "5L")
	d := first.Draft
	d.Items = []ledger.Item{first.Items[0]}
	d.Items[0].Name = "桶装饮用水"
	r := ExpenseReview{Action: "correct", Reason: "统一名称", ID: first.ID, Revision: first.Revision, Replacement: &d, RememberName: true}
	d.Items[0].Spec = "10L"
	if _, err := s.ReviewExpense(ctx, u.ID, r, today); !errors.Is(err, ErrExpenseAlias) {
		t.Fatal(err)
	}
	d.Items[0].Spec = "5L"
	if _, err := s.ReviewExpense(ctx, u.ID, r, today); err != nil {
		t.Fatal(err)
	}
	if e := add(u.ID, "2026-12-02", "5L"); e.Items[0].Name != "桶装饮用水" {
		t.Fatal(e)
	}
	if e := add(u.ID, "2026-12-03", "10L"); e.Items[0].Name != "桶装水" {
		t.Fatal(e)
	}
	if e := add(admin.ID, "2026-12-02", "5L"); e.Items[0].Name != "桶装水" {
		t.Fatal(e)
	}
	if p, err := s.ExpenseReport(ctx, admin.ID, true, today); err != nil || len(p.Aliases) != 0 {
		t.Fatal(err)
	}
	p, err := s.ExpenseReport(ctx, u.ID, false, today)
	if err != nil || len(p.Aliases) != 1 {
		t.Fatal(p, err)
	}
	if err = s.ForgetExpenseAlias(ctx, admin.ID, p.Aliases[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = s.ForgetExpenseAlias(ctx, u.ID, p.Aliases[0].ID); err != nil {
		t.Fatal(err)
	}
	if e := add(u.ID, "2026-12-04", "5L"); e.Items[0].Name != "桶装水" {
		t.Fatal(e)
	}
}
