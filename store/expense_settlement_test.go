package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
)

func testExpenseProof(t *testing.T, s *Store, owner int64, hash string) int64 {
	t.Helper()
	f, err := s.CreateFile(t.Context(), &File{CreatedBy: &owner, SHA256: hash, StoragePath: hash, OriginalName: hash + ".pdf"})
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

func TestExpenseRecheckSerializesOwnerAndReviewer(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	actor := mkUser(t, s, "Employee", false).ID
	admin := mkUser(t, s, "Admin", true).ID
	today := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	for _, day := range []string{"2026-10-01", "2026-11-01"} {
		if _, err := s.RecordExpense(ctx, actor, expenseData(day, 2, 2000), today); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	out := make(chan ledger.Entry, 2)
	for _, day := range []string{"2026-12-01", "2026-12-11"} {
		in := expenseData(day, 2, 2000)
		in.Source = "receipt"
		in.FileID = testExpenseProof(t, s, actor, day)
		e, err := s.RecordExpense(ctx, actor, in, today)
		if err != nil || len(e.Checks) != 1 || !hasCheck(e.Checks, "receipt") {
			t.Fatal(e, err)
		}
		out <- e
	}
	a, b := <-out, <-out
	for uid, e := range map[int64]ledger.Entry{actor: a, admin: b} {
		wg.Go(func() {
			v, err := s.ReviewExpense(ctx, uid, ExpenseReview{ID: e.ID, Revision: 1, Action: "confirm", Reason: "已付"}, today)
			if err != nil {
				t.Error(err)
			}
			out <- v
		})
	}
	wg.Wait()
	p, q := <-out, <-out
	if q.Status == ledger.Pending {
		p, q = q, p
	}
	if p.Status != ledger.Pending || !hasCheck(p.Checks, "quantity") || q.Status != ledger.Posted {
		t.Fatal(p, q)
	}
	r := ExpenseReview{ID: p.ID, Revision: p.Revision, Action: "confirm", Reason: "临时会议"}
	v, err := s.ReviewExpense(ctx, actor, r, today)
	if err != nil || v.Status != ledger.Posted || v.Revision != 3 {
		t.Fatal(v, err)
	}
	if _, err = s.ReviewExpense(ctx, actor, r, today); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestExpenseRecheckPriceAndDelegation(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	u, a, f := mkUser(t, s, "经办人", false).ID, mkUser(t, s, "管理", true).ID, mkUser(t, s, "财务", false).ID
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	add := func(day string, price int64) ledger.Entry {
		in := expenseData(day, 1, price)
		in.Checks = []ledger.Check{{Kind: "payment", Question: "实付？"}}
		e, err := s.RecordExpense(ctx, u, in, now)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	x, y := add("2026-12-11", 300), add("2026-12-15", 3000)
	change := func(actor int64, e ledger.Entry, action string, want error) ledger.Entry {
		t.Helper()
		v, err := s.ReviewExpense(ctx, actor, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: action, Reason: "已核实"}, now)
		if !errors.Is(err, want) {
			t.Fatalf("%s expected %v got %v %#v", action, want, err, v)
		}
		return v
	}
	change(f, y, "confirm", ErrNotFound)
	if err := s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: f, GrantedBy: a, Action: "review_expenses", Target: TargetAll}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.ExpenseReport(ctx, f, true, now); err != nil || len(r.Entries) != 2 || !r.CanReview {
		t.Fatal(r, err)
	}
	change(u, x, "confirm", nil)
	y = change(f, y, "confirm", nil)
	if y.Status != ledger.Pending || !hasCheck(y.Checks, "price") {
		t.Fatal(y)
	}
	change(f, y, "void", ErrForbidden)
	y = change(f, y, "return", nil)
	change(f, y, "confirm", ErrOwnerResponse)
	y = change(u, y, "confirm", nil)
	if y.Status != ledger.Pending || !hasCheck(y.Checks, "resubmitted") {
		t.Fatal(y)
	}
	change(u, y, "confirm", ErrReviewerRequired)
	// The reviewer may request another clarification. Exactly one party
	// must have the item on their day list at each step of the handoff.
	checkQueue := func(actor int64, visible bool) {
		t.Helper()
		w, err := s.Today(ctx, actor, 10, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		if visible && (w.Total != 1 || len(w.Items) != 1 || w.Items[0].Kind != "expense" || w.Items[0].ID != y.ID) ||
			!visible && w.Total != 0 {
			t.Fatalf("actor %d, want visible=%t, got %+v", actor, visible, w)
		}
	}
	checkQueue(u, false)
	checkQueue(f, true)
	y = change(f, y, "return", nil)
	checkQueue(u, true)
	checkQueue(f, false)
	change(f, y, "return", ErrOwnerResponse)
	if !hasCheck(y.Checks, "returned") || hasCheck(y.Checks, "resubmitted") {
		t.Fatal(y.Checks)
	}
	y = change(u, y, "confirm", nil)
	checkQueue(u, false)
	checkQueue(f, true)
	change(u, y, "confirm", ErrReviewerRequired)
	if err := s.RevokePerm(ctx, a, KindActive, f, "review_expenses", TargetAll); err != nil {
		t.Fatal(err)
	}
	change(f, y, "confirm", ErrNotFound)
	if _, err := s.ExpenseReport(ctx, f, true, now); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if z := change(a, y, "confirm", nil); z.Status != ledger.Posted || hasCheck(z.Checks, "resubmitted") {
		t.Fatal(z)
	}
}

func TestExpenseAttachMergeRefundAndRollback(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	u, v := mkUser(t, s, "员工", false).ID, mkUser(t, s, "另一个人", false).ID
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	prev := now.AddDate(0, 0, -32)
	in := expenseData("2026-11-27", 2, 2000)
	original, err := s.RecordExpense(ctx, u, in, now)
	if err != nil {
		t.Fatal(err)
	}
	change := func(id int64, rev int, action string, r ExpenseReview, want error) ledger.Entry {
		t.Helper()
		r.ID, r.Revision, r.Action, r.Reason = id, rev, action, "核过原件"
		e, err := s.ReviewExpense(ctx, u, r, now)
		if !errors.Is(err, want) {
			t.Fatalf("%s want %v got %v %+v", action, want, err, e)
		}
		return e
	}
	change(original.ID, 1, "attach", ExpenseReview{FileID: testExpenseProof(t, s, v, "private")}, ErrNotFound)
	in.Source = "receipt"
	in.FileID = testExpenseProof(t, s, u, "receipt")
	in.Draft.InvoiceNo = "12345678901234567890"
	second, err := s.RecordExpense(ctx, u, in, now)
	if err != nil || !hasCheck(second.Checks, "similar") {
		t.Fatal(second, err)
	}
	report, err := s.ExpenseReport(ctx, u, false, prev)
	if err != nil || len(report.Entries[0].Matches) != 1 {
		t.Fatal(report, err)
	}
	change(second.ID, 1, "confirm", ExpenseReview{}, ErrSeparateExpense)
	change(second.ID, 1, "merge", ExpenseReview{TargetID: original.ID, TargetRevision: 3}, ErrConflict)
	merged := change(second.ID, 1, "merge", ExpenseReview{TargetID: original.ID, TargetRevision: 1}, nil)
	if merged.ID != original.ID || merged.FileID != in.FileID || merged.InvoiceNo != in.Draft.InvoiceNo || merged.Revision != 2 {
		t.Fatal(merged)
	}
	more := testExpenseProof(t, s, u, "more")
	updated := change(original.ID, 2, "attach", ExpenseReview{FileID: more}, nil)
	if len(updated.Proofs) != 1 {
		t.Fatal(updated)
	}
	change(original.ID, 3, "attach", ExpenseReview{FileID: more}, ErrDuplicateExpense)
	if _, err = s.ExpenseReceipt(ctx, u, more); !errors.Is(err, ErrDuplicateExpense) {
		t.Fatal(err)
	}
	if err = s.DeleteUnreferencedFile(ctx, more); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	report, err = s.ExpenseReport(ctx, u, false, prev)
	if err != nil || report.Totals[0].Posted != 4000 || report.Pending != 0 || report.Voided != 1 {
		t.Fatal(report, err)
	}
	refund := ExpenseReview{RefundDate: "2026-12-15", RefundAmount: 1500}
	ref := change(original.ID, 3, "refund", refund, nil)
	change(original.ID, 3, "refund", refund, ErrConflict)
	if ref.SignedTotal() != -1500 || ref.RefundOf != original.ID {
		t.Fatal(ref)
	}
	change(original.ID, 4, "void", ExpenseReview{}, ErrRefundLocked)
	refund.RefundAmount = 2600
	change(original.ID, 4, "refund", refund, ErrRefundAmount)
	refund.RefundAmount = 2500
	change(original.ID, 4, "refund", refund, nil)
	report, err = s.ExpenseReport(ctx, u, false, now)
	if err != nil || report.Totals[0].Posted.String() != "-40.00" {
		t.Fatal(report, err)
	}
	change(ref.ID, 1, "void", ExpenseReview{}, nil)
	report, err = s.ExpenseReport(ctx, u, false, prev)
	if err != nil || report.Entries[1].Refunded != 2500 || report.Entries[1].Revision != 6 {
		t.Fatal(report, err)
	}
}

func TestExpenseCompanyVolumeUsesOnlyVisibleHistory(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	a := mkUser(t, s, "甲", false).ID
	b := mkUser(t, s, "乙", false).ID
	f := mkUser(t, s, "财务", false).ID
	admin := mkUser(t, s, "授权人", true).ID
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	if err := s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: f, GrantedBy: admin, Action: "review_expenses", Target: TargetAll}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		id  int64
		day string
	}{{a, "2026-10-01"}, {a, "2026-11-02"}, {a, "2026-12-03"}, {b, "2026-12-04"}} {
		v, err := s.RecordExpense(ctx, p.id, expenseData(p.day, 2, 1000), now)
		if err != nil || v.Status != ledger.Posted || hasCheck(v.Checks, "quantity") {
			t.Fatal(v, err)
		}
	}
	for _, uid := range []int64{a, b} {
		r, err := s.ExpenseReport(ctx, uid, false, now)
		if err != nil || len(r.Entries) != 1 || r.Entries[0].OwnerID != uid || len(r.Trends) != 0 {
			t.Fatal(r, err)
		}
	}
	r, err := s.ExpenseReport(ctx, f, true, now)
	if err != nil || len(r.Trends) != 1 || r.Trends[0].Quantities != ([3]ledger.Quantity{2000, 2000, 4000}) {
		t.Fatal(r, err)
	}
}
