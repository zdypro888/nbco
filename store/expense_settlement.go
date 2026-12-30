package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

var (
	ErrSeparateExpense  = errors.New("有相似记录。如果是补票请选择合并到原记录，确属另一笔请明确勾选单独入账")
	ErrRefundLocked     = errors.New("存在有效退款时不能更正或作废原费用，退款只能作废")
	ErrRefundAmount     = errors.New("请核对到账日期和退款金额。日期须在支出日至今天之间，累计退款不能超过原实付")
	ErrExpenseMatch     = errors.New("只能将本人待核对的凭据补到币种、金额及发票信息一致的另一笔有效支出")
	ErrOwnerResponse    = errors.New("这笔费用已退回，请经办人先补充说明或更正")
	ErrReviewerRequired = errors.New("这笔费用已重新提交，需要由财务复核人确认")
	ErrProofLimit       = errors.New("每笔费用最多保留 8 份凭据")
)

func (r ExpenseReview) validateExtras() error {
	if r.RememberName && r.Action != "correct" || (r.FileID != 0) != (r.Action == "attach") || (r.TargetID != 0 || r.TargetRevision != 0) != (r.Action == "merge") ||
		(r.RefundDate != "" || r.RefundAmount != 0) != (r.Action == "refund") || r.Separate && r.Action != "confirm" {
		return ErrConflict
	}
	return nil
}

func hasCheck(checks []ledger.Check, kind string) bool {
	return slices.ContainsFunc(checks, func(c ledger.Check) bool { return c.Kind == kind })
}
func withoutCheck(checks []ledger.Check, kind string) []ledger.Check {
	return slices.DeleteFunc(checks, func(c ledger.Check) bool { return c.Kind == kind })
}

// ApplyPendingDecision updates an in-memory entry only. The caller must
// authenticate the actor and refresh checks against the locked owner's
// history before confirmation. Evaluation uses a private synthetic ledger.
func (r ExpenseReview) ApplyPendingDecision(e *ledger.Entry, actor int64, reviewer, newChecks bool) (string, error) {
	if e.Status != ledger.Pending || e.ID != r.ID || e.Revision != r.Revision {
		return "", ErrConflict
	}
	own := actor == e.OwnerID
	if !own && !reviewer {
		return "", ErrForbidden
	}
	returned := hasCheck(e.Checks, "returned")
	switch r.Action {
	case "return":
		if own {
			return "", ErrForbidden
		}
		if returned {
			return "", ErrOwnerResponse
		}
		e.Checks = append(withoutCheck(e.Checks, "resubmitted"), ledger.Check{Kind: "returned", Question: "复核人请你补充说明或更正明细。"})
		return "return", nil
	case "confirm":
		if returned && !own {
			return "", ErrOwnerResponse
		}
		if hasCheck(e.Checks, "resubmitted") && own {
			return "", ErrReviewerRequired
		}
		if newChecks {
			return "recheck", nil
		}
		if hasCheck(e.Checks, "similar") && !r.Separate {
			return "", ErrSeparateExpense
		}
		if returned {
			e.Checks = append(withoutCheck(e.Checks, "returned"), ledger.Check{Kind: "resubmitted", Question: "经办人已补充说明，请复核后确认实付。"})
			return "recheck", nil
		}
		e.Checks = withoutCheck(e.Checks, "resubmitted")
		e.Status = ledger.Posted
		return "confirm", nil
	default:
		return "", ErrConflict
	}
}

func recheckExpense(ctx context.Context, tx pgx.Tx, e ledger.Entry) ([]ledger.Check, bool, error) {
	_, latest, err := assessExpense(ctx, tx, e.OwnerID, e.ID, e.Draft, nil)
	if err != nil {
		return nil, false, err
	}
	// Only newly observed issues require a fresh acknowledgement.
	changed := false
	for _, c := range latest {
		if !slices.Contains(e.Checks, c) {
			changed = true
		}
	}
	for _, c := range e.Checks {
		switch c.Kind {
		case "similar", "price", "quantity", "invoice", "policy":
			continue
		}
		latest = append(latest, c)
	}
	return latest, changed, nil
}

func touchExpense(ctx context.Context, tx pgx.Tx, id, actor int64, action string) error {
	if _, err := tx.Exec(ctx, `UPDATE expenses SET revision=revision+1,updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	_, err := snapshotExpense(ctx, tx, id, actor, action)
	return err
}

func refundExpense(ctx context.Context, tx pgx.Tx, parent ledger.Entry, r ExpenseReview, today time.Time) (ledger.Entry, error) {
	var zero ledger.Entry
	if parent.Status != ledger.Posted || r.RefundAmount <= 0 || r.RefundAmount > parent.Total-parent.Refunded || r.RefundDate < parent.Date {
		return zero, ErrRefundAmount
	}
	d := ledger.Draft{Date: r.RefundDate, Currency: parent.Currency, Total: r.RefundAmount, Merchant: parent.Merchant, Category: parent.Category,
		Purpose: r.Reason, Items: []ledger.Item{{Name: fmt.Sprintf("退款 · 原费用 #%d", parent.ID), Amount: r.RefundAmount}}}
	if err := d.Normalize(today); err != nil {
		return zero, ErrRefundAmount
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO expenses(owner_id,spent_on,details,source,status,refund_of,reviewer_id,explanation)
 VALUES($1,$2,$3,'refund','posted',$4,$1,$5) RETURNING id`, parent.OwnerID, d.Date, d, parent.ID, r.Reason).Scan(&id); err != nil {
		return zero, err
	}
	if err := touchExpense(ctx, tx, parent.ID, parent.OwnerID, "refund"); err != nil {
		return zero, err
	}
	return finishExpense(ctx, tx, id, parent.OwnerID, "refund")
}

func addProof(ctx context.Context, tx pgx.Tx, e *ledger.Entry, fileID int64) error {
	if fileID <= 0 {
		return ErrExpenseMatch
	}
	if len(e.Proofs) >= 7 && e.FileID != 0 {
		return ErrProofLimit
	}
	var hash string
	if err := tx.QueryRow(ctx, `SELECT sha256 FROM files WHERE id=$1 AND created_by=$2 AND sha256<>'' FOR KEY SHARE`, fileID, e.OwnerID).Scan(&hash); err != nil {
		return wrapErr(err)
	}
	var err error
	if e.FileID == 0 {
		_, err = tx.Exec(ctx, `UPDATE expenses SET file_id=$1,receipt_hash=$2 WHERE id=$3`, fileID, hash, e.ID)
		e.FileID = fileID
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO expense_proofs(expense_id,file_id,receipt_hash) VALUES ($1,$2,$3)`, e.ID, fileID, hash)
		e.Proofs = append(e.Proofs, ledger.Proof{FileID: fileID})
	}
	if errors.Is(wrapErr(err), ErrConflict) {
		return ErrDuplicateExpense
	}
	if err != nil {
		return err
	}
	return resolveReceiptIntake(ctx, tx, e.OwnerID, fileID)
}

func attachProof(ctx context.Context, tx pgx.Tx, e ledger.Entry, r ExpenseReview) (ledger.Entry, error) {
	var zero ledger.Entry
	files := []int64{r.FileID}
	if r.Action == "merge" {
		if e.Status != ledger.Pending || e.ID == r.TargetID || e.FileID == 0 || hasCheck(e.Checks, "returned") || hasCheck(e.Checks, "resubmitted") {
			return zero, ErrExpenseMatch
		}
		target, err := scanExpense(tx.QueryRow(ctx, expenseRow+`WHERE e.id=$1 AND e.owner_id=$2 FOR UPDATE OF e`, r.TargetID, e.OwnerID))
		if err != nil {
			return zero, err
		}
		if target.Revision != r.TargetRevision || target.Status == ledger.Voided {
			return zero, ErrConflict
		}
		if target.RefundOf != 0 || e.Total != target.Total || e.Currency != target.Currency {
			return zero, ErrExpenseMatch
		}
		if e.InvoiceNo != "" {
			if target.InvoiceNo != "" && (e.InvoiceKey() != target.InvoiceKey() || ledger.MatchKey(target.InvoiceNo) != ledger.MatchKey(e.InvoiceNo)) {
				return zero, ErrExpenseMatch
			}
			if target.InvoiceNo == "" {
				target.InvoiceNo, target.InvoiceCode = e.InvoiceNo, e.InvoiceCode
				if target.Merchant == "" {
					target.Merchant = e.Merchant
				}
				if target.InvoiceKey() != e.InvoiceKey() {
					return zero, ErrExpenseMatch
				}
			}
		}
		// Release active claims only within this transaction. Both revisions
		// and their file references remain available for historical inspection.
		if _, err = tx.Exec(ctx, `UPDATE expenses SET status='void',reviewer_id=$2,explanation=$3,updated_at=now(),revision=revision+1
    WHERE id=$1`, e.ID, e.OwnerID, fmt.Sprintf("补入费用 #%d。%s", target.ID, r.Reason)); err != nil {
			return zero, err
		}
		if _, err = snapshotExpense(ctx, tx, e.ID, e.OwnerID, "merge"); err != nil {
			return zero, err
		}
		files = []int64{e.FileID}
		for _, proof := range e.Proofs {
			files = append(files, proof.FileID)
		}
		e = target
	}
	for _, id := range files {
		if err := addProof(ctx, tx, &e, id); err != nil {
			return zero, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE expenses SET details=$2,invoice_key=NULLIF($3,''),revision=revision+1,updated_at=now()
   WHERE id=$1`, e.ID, e.Draft, e.InvoiceKey()); err != nil {
		if errors.Is(wrapErr(err), ErrConflict) {
			return zero, ErrDuplicateExpense
		}
		return zero, err
	}
	note := r.Reason
	if r.Action == "merge" {
		note = fmt.Sprintf("来自费用 #%d。%s", r.ID, note)
	}
	attached, err := snapshotExpenseNote(ctx, tx, e.ID, e.OwnerID, "attach", note)
	if err != nil {
		return zero, err
	}
	return attached, tx.Commit(ctx)
}
