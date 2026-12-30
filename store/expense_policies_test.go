package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
)

func TestExpensePolicyDraftReviewRecheckAndRetire(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	admin, reviewer, user := mkUser(t, s, "Boss", true), mkUser(t, s, "Reviewer", false), mkUser(t, s, "Employee", false)
	today := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	d := ExpensePolicyDraft{Category: "茶水", Body: "活动额外购水请说明用途。", RequireNote: true}
	if _, err := s.ProposeExpensePolicy(ctx, user.ID, d); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if err := s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: reviewer.ID, GrantedBy: admin.ID, Action: "review_expenses", Target: "_all"}); err != nil {
		t.Fatal(err)
	}
	id, err := s.ProposeExpensePolicy(ctx, reviewer.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProposeExpensePolicy(ctx, reviewer.ID, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = s.DecideExpensePolicy(ctx, reviewer.ID, id, "publish"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if r, err := s.ExpenseReport(ctx, user.ID, false, today); err != nil || len(r.Policies) != 0 {
		t.Fatal(r, err)
	}
	if r, err := s.ExpenseReport(ctx, admin.ID, true, today); err != nil || len(r.Policies) != 1 || r.Policies[0].Status != "draft" {
		t.Fatal(r, err)
	}
	in := expenseData("2026-12-15", 1, 3300)
	in.Draft.Category = d.Category
	in.Checks = []ledger.Check{{Kind: "context", Question: "有工作用途吗？"}}
	e, err := s.RecordExpense(ctx, user.ID, in, today)
	if err != nil || hasCheck(e.Checks, "policy") {
		t.Fatal(e, err)
	}
	if err = s.DecideExpensePolicy(ctx, admin.ID, id, "publish"); err != nil {
		t.Fatal(err)
	}
	if err = s.DecideExpensePolicy(ctx, admin.ID, id, "publish"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if r, err := s.ExpenseReport(ctx, user.ID, false, today); err != nil || len(r.Policies) != 1 || r.Policies[0].Proposer != "" {
		t.Fatal(r, err)
	}
	confirm := func(e ledger.Entry) ledger.Entry {
		t.Helper()
		got, err := s.ReviewExpense(ctx, user.ID, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: "confirm", Reason: "临时会议"}, today)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	e = confirm(e)
	if e.Status != ledger.Pending || !hasCheck(e.Checks, "policy") {
		t.Fatal(e)
	}
	e = confirm(e)
	if e.Status != ledger.Posted {
		t.Fatal(e)
	}
	in.Draft.Date = "2026-12-16"
	e, err = s.RecordExpense(ctx, user.ID, in, today)
	if err != nil || !hasCheck(e.Checks, "policy") {
		t.Fatal(e, err)
	}
	if err = s.DecideExpensePolicy(ctx, admin.ID, id, "retire"); err != nil {
		t.Fatal(err)
	}
	e = confirm(e)
	if hasCheck(e.Checks, "policy") || e.Status != ledger.Posted {
		t.Fatal(e)
	}
	if r, err := s.ExpenseReport(ctx, reviewer.ID, true, today); err != nil || len(r.Policies) != 0 || len(r.Suggestions) != 1 || r.Suggestions[0].Repeated != 2 {
		t.Fatal(r, err)
	}
	if r, err := s.ExpenseReport(ctx, user.ID, false, today); err != nil || len(r.Suggestions) != 0 {
		t.Fatal(r, err)
	}
	f := testExpenseProof(t, s, user.ID, "proof")
	if _, err = s.ReviewExpense(ctx, user.ID, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: "attach", Reason: "补了活动发票", FileID: f}, today); err != nil {
		t.Fatal(err)
	}
	history, err := s.ExpenseHistory(ctx, user.ID, e.ID)
	if err != nil || !strings.Contains(history[0].Note, "活动发票") || history[0].Entry.Explanation != "临时会议" {
		t.Fatal(history, err)
	}
}
