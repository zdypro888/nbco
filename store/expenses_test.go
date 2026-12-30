package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
)

func expenseData(date string, q, price int64) ExpenseInput {
	return ExpenseInput{Source: "text", Draft: ledger.Draft{Date: date, Currency: "CNY", Total: ledger.Money(q * price), Items: []ledger.Item{{Name: "桶装水", Unit: "桶", Quantity: ledger.Quantity(q * 1000), Amount: ledger.Money(q * price)}}}}
}

func TestExpenseScopeAndReview(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	admin := mkUser(t, s, "管理员", true)
	u := mkUser(t, s, "本人", false)
	peer := mkUser(t, s, "同事", false)
	today := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	add := func(actor int64, in ExpenseInput) ledger.Entry {
		t.Helper()
		e, err := s.RecordExpense(ctx, actor, in, today)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, day := range []string{"2026-10-29", "2026-11-30", "2026-12-01"} {
		if e := add(u.ID, expenseData(day, 2, 2000)); e.Status != ledger.Posted {
			t.Fatal(e)
		}
	}
	in := expenseData("2026-12-27", 2, 2000)
	in.RequestKey = "first"
	e := add(u.ID, in)
	if e.Status != ledger.Pending || len(e.Checks) != 1 || e.Checks[0].Kind != "quantity" {
		t.Fatal(e)
	}
	if again := add(u.ID, in); again.ID != e.ID {
		t.Fatal(again)
	}
	if _, err := s.ExpenseReport(ctx, peer.ID, true, today); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if r, err := s.ExpenseReport(ctx, peer.ID, false, today); err != nil || len(r.Entries) > 0 {
		t.Fatal(r, err)
	}
	r, err := s.ExpenseReport(ctx, admin.ID, true, today)
	if err != nil || r.Posted != 1 || r.Pending != 1 || r.Totals[0].Posted != 4000 || r.Totals[0].Pending != 4000 {
		t.Fatal(r, err)
	}
	review := ExpenseReview{ID: e.ID, Revision: 1, Action: "confirm", Reason: "年末活动临时用水"}
	if _, err := s.ReviewExpense(ctx, peer.ID, review, today); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if v, err := s.ReviewExpense(ctx, u.ID, review, today); err != nil || v.Status != ledger.Posted || v.Revision != 2 || v.Explanation != review.Reason {
		t.Fatal(v, err)
	}
	if _, err := s.ReviewExpense(ctx, u.ID, review, today); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	r, err = s.ExpenseReport(ctx, u.ID, false, today)
	if err != nil || r.Posted != 2 || r.Pending != 0 || len(r.Trends) != 1 || r.Totals[0].Posted != 8000 {
		t.Fatal(r, err)
	}
	fix := expenseData("2026-12-27", 1, 2000)
	review = ExpenseReview{ID: e.ID, Revision: 2, Action: "correct", Reason: "实为一桶", Replacement: &fix.Draft}
	if _, err := s.ReviewExpense(ctx, admin.ID, review, today); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if v, err := s.ReviewExpense(ctx, u.ID, review, today); err != nil || v.Total != 2000 || v.Revision != 3 {
		t.Fatal(v, err)
	}
	review = ExpenseReview{ID: e.ID, Revision: 3, Action: "void", Reason: "商家退回"}
	if v, err := s.ReviewExpense(ctx, admin.ID, review, today); err != nil || v.Status != ledger.Voided || v.Reviewer != admin.Name {
		t.Fatal(v, err)
	}
	if r, err := s.ExpenseReport(ctx, u.ID, false, today); err != nil || r.Voided != 1 || r.Totals[0].Posted != 4000 {
		t.Fatal(r, err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM expense_events WHERE expense_id=$1", e.ID).Scan(&n); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	if err = s.SetUserStatus(ctx, admin.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ExpenseReport(ctx, admin.ID, true, today); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
}

func TestExpenseReceiptConcurrentAndDuplicates(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	a, b := mkUser(t, s, "甲", false), mkUser(t, s, "乙", true)
	today := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	file := func(uid int64, hash string) int64 {
		f, err := s.CreateFile(ctx, &File{CreatedBy: &uid, SHA256: hash, StoragePath: hash, OriginalName: "凭据.pdf"})
		if err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	in := expenseData("2026-12-05", 1, 2500)
	in.Source = "receipt"
	in.FileID = file(a.ID, "receipt-1")
	in.Draft.InvoiceNo = "00123456789012345678"
	if _, err := s.ExpenseReceipt(ctx, b.ID, in.FileID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.RecordExpense(ctx, b.ID, in, today); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan error, 4)
	for i := range 4 {
		group.Go(func() {
			v := in
			v.Draft.Items = append([]ledger.Item(nil), in.Draft.Items...)
			v.RequestKey = fmt.Sprint(i)
			_, err := s.RecordExpense(ctx, a.ID, v, today)
			results <- err
		})
	}
	group.Wait()
	close(results)
	var created int
	for err := range results {
		if err == nil {
			created++
		} else if !errors.Is(err, ErrDuplicateExpense) {
			t.Fatal(err)
		}
	}
	if created != 1 {
		t.Fatal(created)
	}
	report, err := s.ExpenseReport(ctx, a.ID, false, today)
	if err != nil || report.Pending != 1 || report.Posted != 0 || report.Entries[0].Checks[0].Kind != "receipt" {
		t.Fatal(report, err)
	}
	if err := s.DeleteUnreferencedFile(ctx, in.FileID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.ExpenseReceipt(ctx, b.ID, file(b.ID, "receipt-1")); !errors.Is(err, ErrDuplicateExpense) {
		t.Fatal(err)
	}
	in.FileID = file(b.ID, "receipt-2")
	if _, err := s.RecordExpense(ctx, b.ID, in, today); !errors.Is(err, ErrDuplicateExpense) {
		t.Fatal(err)
	}
	in.Draft.InvoiceNo = ""
	in.FileID = file(b.ID, "receipt-1")
	if _, err := s.RecordExpense(ctx, b.ID, in, today); !errors.Is(err, ErrDuplicateExpense) {
		t.Fatal(err)
	}
}

func TestExpenseFromTelegramAlbumAndEditedReceipt(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	u := mkUser(t, db, "holder", false)
	addFile := func(name string) int64 {
		in, err := db.CreateFileIntake(ctx, FileIntake{UserID: u.ID, Source: "telegram", ExternalRef: "30:" + name, OriginalName: name})
		if err != nil {
			t.Fatal(err)
		}
		f, err := db.CreateFile(ctx, &File{Source: "telegram", OriginalName: name, SHA256: name, StoragePath: name, CreatedBy: &u.ID})
		if err != nil {
			t.Fatal(err)
		}
		id, err := db.CompleteFileIntake(ctx, in.ID, f.ID, "media-group:30")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, second := addFile("bill.pdf"), addFile("second.pdf")
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	in := expenseData("2026-12-12", 1, 1000)
	in.Source, in.FileID = "receipt", first
	in.Checks = []ledger.Check{{Kind: "receipt", Question: "请核对票面信息"}}
	e, err := db.RecordExpense(ctx, u.ID, in, now)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := db.MaterialCases(ctx, u.ID, false, 10)
	if err != nil || len(cases) != 1 || len(cases[0].Files) != 1 || cases[0].Files[0].ID != second {
		t.Fatal(cases, err)
	}
	corrected := expenseData("2026-12-12", 1, 2000)
	changed, err := db.ReviewExpense(ctx, u.ID, ExpenseReview{ID: e.ID, Revision: e.Revision, Action: "correct", Replacement: &corrected.Draft, Reason: "更正识别金额"}, now)
	if err != nil || changed.Status != ledger.Pending || changed.Total != 2000 || changed.FileID != first {
		t.Fatal(changed, err)
	}
	in.FileID = second
	if _, err = db.RecordExpense(ctx, u.ID, in, now); err != nil {
		t.Fatal(err)
	}
	if open, err := db.MaterialCases(ctx, u.ID, false, 10); err != nil || len(open) != 0 {
		t.Fatal(open, err)
	}
}
