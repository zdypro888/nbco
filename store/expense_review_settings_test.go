package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
)

func TestExpenseSettingsReplayReplaceRetireAndRecheck(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	a, b, u := mkUser(t, s, "Admin", true).ID, mkUser(t, s, "Co-admin", true).ID, mkUser(t, s, "Employee", false).ID
	now := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	category := "费用 A"
	d := ExpensePolicyDraft{Category: category, Body: "按最近一个月核对", Settings: &ledger.ReviewSettings{PriceRisePct: 20, QuantityRisePct: 10, HistoryMonths: 1, MatchDays: 0}}
	if _, err := s.PreviewExpensePolicy(ctx, u, now, category, d.Settings); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.ProposeExpensePolicy(ctx, u, d); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	d.RequireNote = true
	if _, err := s.ProposeExpensePolicy(ctx, a, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	d.RequireNote = false
	id, err := s.ProposeExpensePolicy(ctx, a, d)
	if err != nil {
		t.Fatal(err)
	}
	d.Category = "费用ａ"
	if _, err = s.ProposeExpensePolicy(ctx, a, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	in := expenseData("2026-12-31", 10, 100)
	in.Draft.Category = d.Category
	if e, err := s.RecordExpense(ctx, u, in, now); err != nil || e.Status != ledger.Posted {
		t.Fatal(e, err)
	}
	in = expenseData("2027-01-02", 11, 120)
	in.Draft.Category = d.Category
	in.Checks = []ledger.Check{{Kind: "context", Question: "请确认用途"}}
	e, err := s.RecordExpense(ctx, u, in, now)
	if err != nil || len(e.Checks) != 1 {
		t.Fatal(e, err)
	}
	v, err := s.PreviewExpensePolicy(ctx, a, now, category, d.Settings)
	if err != nil || v.Current != ledger.DefaultReviewSettings() || v.ReplaceID != 0 || v.Sample != 1 || v.Added != 1 || v.Trial.Quantity.Alerts != 1 || v.Trial.Price.Alerts != 1 {
		t.Fatal(v, v.Trial, err)
	}
	if err := s.DecideExpensePolicy(ctx, a, id, "publish"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := s.DecideExpensePolicyReplacing(ctx, u, id, "publish", &v.ReplaceID); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if err := s.DecideExpensePolicyReplacing(ctx, a, id, "publish", &v.ReplaceID); err != nil {
		t.Fatal(err)
	}
	confirm := func(e ledger.Entry) ledger.Entry {
		got, err := s.ReviewExpense(ctx, u, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: "confirm", Reason: "临时增加"}, now)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	e = confirm(e)
	if e.Status != ledger.Pending || !hasCheck(e.Checks, "price") || !hasCheck(e.Checks, "quantity") {
		t.Fatal(e)
	}
	e = confirm(e)
	if e.Status != ledger.Posted {
		t.Fatal(e)
	}
	r, err := s.ExpenseReport(ctx, u, false, now)
	if err != nil || len(r.Trends) != 1 || len(r.PriceAlerts) != 1 || len(r.Policies) != 1 || r.Policies[0].Proposer != "" || *r.Policies[0].Settings != *d.Settings {
		t.Fatal(r, err)
	}

	note, err := s.ProposeExpensePolicy(ctx, a, ExpensePolicyDraft{Category: d.Category, Body: d.Body, RequireNote: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DecideExpensePolicy(ctx, a, note, "publish"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i, actor := range []int64{a, b} {
		d.Settings.PriceRisePct = 30 + i
		next, err := s.ProposeExpensePolicy(ctx, actor, d)
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() { results <- s.DecideExpensePolicyReplacing(ctx, actor, next, "publish", &id) })
	}
	wg.Wait()
	won, lost := <-results, <-results
	if won != nil {
		won, lost = lost, won
	}
	if won != nil || !errors.Is(lost, ErrConflict) {
		t.Fatal(won, lost)
	}
	v, err = s.PreviewExpensePolicy(ctx, b, now, category, nil)
	if err != nil || v.ReplaceID == id || v.ReplaceID == 0 || v.Explained != 1 || v.Current.PriceRisePct < 30 {
		t.Fatal(v, err)
	}
	if err := s.DecideExpensePolicy(ctx, a, v.ReplaceID, "retire"); err != nil {
		t.Fatal(err)
	}
	r, err = s.ExpenseReport(ctx, u, false, now)
	if err != nil || len(r.Policies) != 1 || r.Policies[0].ID != note || len(r.Trends) != 0 || len(r.PriceAlerts) != 0 || r.Entries[0].Status != ledger.Posted || r.Entries[0].Revision != e.Revision {
		t.Fatal(r, err)
	}
}

func TestExpenseProofWindowCrossesCalendarAndKeepsReportScoped(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	a, u, other := mkUser(t, s, "Admin", true).ID, mkUser(t, s, "Staff", false).ID, mkUser(t, s, "Other", false).ID
	now := time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC)
	month := now.AddDate(0, -1, 0)
	add := func(who int64, day string, receipt bool) ledger.Entry {
		in := expenseData(day, 1, 110)
		if receipt {
			in.Source = "receipt"
			in.FileID = testExpenseProof(t, s, who, day)
		}
		e, err := s.RecordExpense(ctx, who, in, now)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	before := add(u, "2026-12-27", true)
	after := add(u, "2027-02-01", false)
	add(other, "2027-02-01", false)
	first := add(u, "2027-01-01", true)
	last := add(u, "2027-01-31", true)
	if len(first.Matches) != 1 || first.Matches[0].ID != before.ID || len(last.Matches) != 1 || last.Matches[0].ID != after.ID {
		t.Fatal(first, last)
	}
	r, err := s.ExpenseReport(ctx, u, false, month)
	if err != nil || r.Pending != 2 || len(r.Entries) != 2 || len(r.Entries[0].Matches) != 1 || len(r.Entries[1].Matches) != 1 {
		t.Fatal(r, err)
	}
	d := ExpensePolicyDraft{Body: "限定同日核对", Settings: &ledger.ReviewSettings{PriceRisePct: 50, QuantityRisePct: 50, HistoryMonths: 1, MatchDays: 0}}
	id, err := s.ProposeExpensePolicy(ctx, a, d)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.PreviewExpensePolicy(ctx, a, month, "", d.Settings)
	if err != nil || v.PendingReceipts != 2 || v.Baseline.MatchedReceipts != 2 || v.Trial.MatchedReceipts != 0 {
		t.Fatal(v, v.Trial, err)
	}
	if err := s.DecideExpensePolicyReplacing(ctx, a, id, "publish", &v.ReplaceID); err != nil {
		t.Fatal(err)
	}
	r, err = s.ExpenseReport(ctx, u, false, month)
	if err != nil || r.Pending != 2 || r.Posted != 0 || len(r.Entries[0].Matches)+len(r.Entries[1].Matches) != 0 {
		t.Fatal(r, err)
	}
	r, err = s.ExpenseReport(ctx, a, true, month)
	if err != nil || len(r.Entries) != 2 || r.Posted != 0 {
		t.Fatal(r, err)
	}
}
