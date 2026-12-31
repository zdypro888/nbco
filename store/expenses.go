package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

var (
	ErrDuplicateExpense = errors.New("这张凭据或发票已经登记，请核对原记录，不要重复入账")
	ErrExpenseLimit     = errors.New("查询期间记录过多，无法生成完整报表")
)

type ExpenseInput struct {
	Draft      ledger.Draft
	FileID     int64
	Source     string
	RequestKey string
	Checks     []ledger.Check
}

// All callers, including direct report downloads, recheck the current actor.
// The row lock serializes history reads and inserts for one person without
// holding a transaction open during OCR or model calls.
func expenseAccess(ctx context.Context, tx pgx.Tx, actor int64, writing bool) (bool, error) {
	q := `WITH RECURSIVE ` + effectiveActiveGrantsCTE + `
 SELECT is_superadmin OR EXISTS (SELECT 1 FROM effective_active WHERE user_id=$1 AND action='review_expenses' AND target='_all')
 FROM users WHERE id=$1 AND status='active' AND NOT is_worker`
	if writing {
		q += " FOR NO KEY UPDATE"
	}
	var admin bool
	err := tx.QueryRow(ctx, q, actor).Scan(&admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrForbidden
	}
	return admin, err
}

const expenseRow = `SELECT e.id,e.owner_id,u.name,COALESCE(e.file_id,0),COALESCE(f.original_name,''),
 e.source,e.details,e.status,e.revision,e.checks,e.explanation,COALESCE(r.name,''),e.updated_at,
 coalesce(e.refund_of,0),coalesce((SELECT sum((rf.details->>'total')::numeric)*100 FROM expenses rf
   WHERE rf.refund_of=e.id AND rf.status='posted'),0)::bigint,
 coalesce((SELECT jsonb_agg(jsonb_build_object('file_id',p.file_id,'filename',pf.original_name) ORDER BY p.file_id)
   FROM expense_proofs p JOIN files pf ON pf.id=p.file_id
   WHERE p.expense_id=e.id AND p.file_id IS DISTINCT FROM e.file_id),'[]')
 FROM expenses e JOIN users u ON u.id=e.owner_id LEFT JOIN files f ON e.file_id=f.id
 LEFT JOIN users r ON e.reviewer_id=r.id `

func scanExpense(row pgx.Row) (ledger.Entry, error) {
	var e ledger.Entry
	err := row.Scan(&e.ID, &e.OwnerID, &e.Owner, &e.FileID, &e.Filename, &e.Source, &e.Draft, &e.Status, &e.Revision, &e.Checks, &e.Explanation, &e.Reviewer, &e.UpdatedAt, &e.RefundOf, &e.Refunded, &e.Proofs)
	return e, wrapErr(err)
}

// Month boundaries control report rows, never the proof matching window.
// Outside the report month, load only posted history and nearby originals.
func expenseHistory(ctx context.Context, tx pgx.Tx, ownerID, exclude int64, month time.Time, months, days int) ([]ledger.Entry, error) {
	start := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	date := func(v time.Time) string { return v.Format(time.DateOnly) }
	first, matchFrom, last := date(start.AddDate(0, -months, 0)), date(start.AddDate(0, 0, -days)), date(end.AddDate(0, 0, days))
	rows, err := tx.Query(ctx, expenseRow+`
 WHERE ($1::bigint=0 OR e.owner_id=$1) AND e.spent_on >= $2 AND e.spent_on < $3 AND e.id<>$4
 AND ((e.spent_on >= $5 AND e.spent_on < $6)
   OR (e.status='posted' AND e.spent_on >= $7 AND e.spent_on < $5)
   OR (e.status<>'void' AND e.refund_of IS NULL AND e.spent_on >= $8))
 ORDER BY e.spent_on DESC,e.id DESC LIMIT $9`, ownerID, min(first, matchFrom), last, exclude, date(start), date(end), first, matchFrom, ledger.MaxEntries+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []ledger.Entry
	for rows.Next() {
		if len(entries) == ledger.MaxEntries {
			return nil, ErrExpenseLimit
		}
		e, err := scanExpense(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func (s *Store) ExpenseReport(ctx context.Context, actor int64, team bool, month time.Time) (ledger.Report, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return ledger.Report{}, err
	}
	defer tx.Rollback(ctx)
	admin, err := expenseAccess(ctx, tx, actor, false)
	if err != nil {
		return ledger.Report{}, err
	}
	scope := actor
	if team {
		if !admin {
			return ledger.Report{}, ErrForbidden
		}
		scope = 0
	}
	policies, err := expensePolicies(ctx, tx, team)
	if err != nil {
		return ledger.Report{}, err
	}
	plan := ledger.PublishedPlan(policies)
	months, days := plan.Bounds()
	if team {
		days = 0
	}
	entries, err := expenseHistory(ctx, tx, scope, 0, month, months, days)
	if err != nil {
		return ledger.Report{}, err
	}
	r := plan.Summarize(month, team, entries)
	r.CanReview = admin
	r.Policies = policies
	if !team {
		plan.SuggestMatches(r.Entries, entries)
		r.Aliases, err = expenseAliases(ctx, tx, actor)
		if err != nil {
			return ledger.Report{}, err
		}
	}
	return r, tx.Commit(ctx)
}

// Only the owner may submit a file for recognition. Access through a task
// or shared conversation does not grant the right to reuse it as a receipt.
func (s *Store) ExpenseReceipt(ctx context.Context, actor, fileID int64) (*File, error) {
	f, err := s.FileByID(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if f.CreatedBy == nil || *f.CreatedBy != actor {
		return nil, ErrNotFound
	}
	var exists bool
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM expense_proofs WHERE receipt_hash=$1 AND active)`, f.SHA256).Scan(&exists); err != nil {
		return nil, err
	}
	if exists {
		return nil, ErrDuplicateExpense
	}
	return f, nil
}

func assessExpense(ctx context.Context, tx pgx.Tx, ownerID, exclude int64, d ledger.Draft, extra []ledger.Check) (string, []ledger.Check, error) {
	day, _ := time.Parse(time.DateOnly, d.Date)
	// Publication waits for the current registration or acknowledgement.
	if _, err := tx.Exec(ctx, "LOCK TABLE expense_policies IN SHARE MODE"); err != nil {
		return "", nil, err
	}
	rules, err := expensePolicies(ctx, tx, false)
	if err != nil {
		return "", nil, err
	}
	plan := ledger.PublishedPlan(rules)
	history, err := expenseHistory(ctx, tx, ownerID, exclude, day, plan.Effective(d.Category).HistoryMonths, 0)
	if err != nil {
		return "", nil, err
	}
	checks := append(plan.Assess(d, history), extra...)
	for _, rule := range rules {
		if rule.RequireNote && rule.Applies(d.Category) {
			checks = append(checks, rule.Check())
		}
	}
	if len(checks) > 0 {
		return ledger.Pending, checks, nil
	}
	return ledger.Posted, []ledger.Check{}, nil
}

func finishExpense(ctx context.Context, tx pgx.Tx, id, actor int64, action string) (ledger.Entry, error) {
	e, err := snapshotExpense(ctx, tx, id, actor, action)
	if err != nil {
		return e, err
	}
	return e, tx.Commit(ctx)
}

func snapshotExpense(ctx context.Context, tx pgx.Tx, id, actor int64, action string) (ledger.Entry, error) {
	return snapshotExpenseNote(ctx, tx, id, actor, action, "")
}
func snapshotExpenseNote(ctx context.Context, tx pgx.Tx, id, actor int64, action, note string) (ledger.Entry, error) {
	e, err := scanExpense(tx.QueryRow(ctx, expenseRow+" WHERE e.id=$1", id))
	if err != nil {
		return e, err
	}
	if action == "record" && e.Status == ledger.Pending && e.FileID != 0 {
		day, _ := time.Parse(time.DateOnly, e.Date)
		rules, err := expensePolicies(ctx, tx, false)
		if err != nil {
			return e, err
		}
		plan := ledger.PublishedPlan(rules)
		history, err := expenseHistory(ctx, tx, e.OwnerID, e.ID, day, 0, plan.Effective(e.Category).MatchDays)
		if err != nil {
			return e, err
		}
		tmp := []ledger.Entry{e}
		plan.SuggestMatches(tmp, history)
		e = tmp[0]
	}
	_, err = tx.Exec(ctx, `INSERT INTO expense_events(expense_id,revision,actor_id,action,snapshot,note)
    VALUES ($1,$2,$3,$4,$5,$6)`, id, e.Revision, actor, action, e, note)
	if err != nil {
		return ledger.Entry{}, err
	}
	return e, nil
}

// ExpenseRegistration proves a lost response using the immutable first
// revision, even if a reviewer has since corrected or voided the expense.
func (s *Store) ExpenseRegistration(ctx context.Context, actor int64, requestKey string, since time.Time) (ledger.Entry, error) {
	var e ledger.Entry
	err := s.pool.QueryRow(ctx, `SELECT a.snapshot
		FROM expenses e JOIN expense_events a ON a.expense_id=e.id AND a.revision=1
		JOIN users u ON e.owner_id=u.id
		WHERE e.owner_id=$1 AND e.request_key=$2 AND a.created_at >= $3
		  AND u.status='active' AND NOT u.is_worker AND a.action='record'`, actor, requestKey, since).Scan(&e)
	return e, wrapErr(err)
}

func (s *Store) RecordExpense(ctx context.Context, actor int64, in ExpenseInput, today time.Time) (ledger.Entry, error) {
	var empty ledger.Entry
	if err := in.Draft.Normalize(today); err != nil {
		return empty, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	if _, err = expenseAccess(ctx, tx, actor, true); err != nil {
		return empty, err
	}
	if in.RequestKey != "" {
		saved, err := scanExpense(tx.QueryRow(ctx, expenseRow+" WHERE e.owner_id=$1 AND e.request_key=$2", actor, in.RequestKey))
		if err == nil {
			return saved, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return empty, err
		}
	}
	var hash string
	if in.Source != "manual" && in.Source != "text" && in.Source != "receipt" {
		return empty, ErrConflict
	}
	if in.FileID != 0 {
		err = tx.QueryRow(ctx, `SELECT sha256 FROM files WHERE id=$1 AND created_by=$2 FOR KEY SHARE`, in.FileID, actor).Scan(&hash)
		if err != nil {
			return empty, wrapErr(err)
		}
		if hash == "" {
			return empty, ErrNotFound
		}
	}
	// An extracted document alone cannot attest to payment, even when
	// recognition did not surface any other concerns.
	if in.Source == "receipt" && len(in.Checks) == 0 {
		in.Checks = []ledger.Check{{Kind: "receipt", Question: "请对照原件核对明细和实际付款情况。"}}
	}
	var note string
	if in.Source != "manual" {
		note, err = applyExpenseNames(ctx, tx, actor, &in.Draft)
		if err != nil {
			return empty, err
		}
	}
	status, checks, err := assessExpense(ctx, tx, actor, 0, in.Draft, in.Checks)
	if err != nil {
		return empty, err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO expenses(owner_id,spent_on,details,source,file_id,receipt_hash,invoice_key,request_key,status,checks)
 VALUES ($1,$2,$3,$4,NULLIF($5::bigint,0),NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),$9,$10) RETURNING id`,
		actor, in.Draft.Date, in.Draft, in.Source, in.FileID, hash, in.Draft.InvoiceKey(), in.RequestKey, status, checks).Scan(&id)
	if errors.Is(wrapErr(err), ErrConflict) {
		return empty, ErrDuplicateExpense
	}
	if err != nil {
		return empty, err
	}
	if in.FileID > 0 {
		if err := resolveReceiptIntake(ctx, tx, actor, in.FileID); err != nil {
			return empty, err
		}
	}
	e, err := snapshotExpenseNote(ctx, tx, id, actor, "record", note)
	if err != nil {
		return empty, err
	}
	return e, tx.Commit(ctx)
}

// A receipt picked from the existing library may already be waiting for
// instructions. Move only this file out of a personal intake, never its
// album siblings or an active workflow. Both changes commit together.
func resolveReceiptIntake(ctx context.Context, tx pgx.Tx, actor, fileID int64) error {
	rows, err := tx.Query(ctx, `DELETE FROM material_case_files cf USING material_cases c
		WHERE cf.case_id=c.id AND cf.file_id=$1 AND c.owner_id=$2
		AND c.source IN ('api','telegram') AND c.status IN ('received','needs_input')
		RETURNING cf.case_id`, fileID, actor)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE material_cases c SET status='completed',completed_at=now(),updated_at=now()
		WHERE c.id=ANY($1) AND c.owner_id=$2 AND c.status IN ('received','needs_input')
		AND NOT EXISTS (SELECT 1 FROM material_case_files cf WHERE cf.case_id=c.id)`, ids, actor)
	return err
}

type ExpenseReview struct {
	RememberName   bool          `json:"remember_name,omitempty"`
	Separate       bool          `json:"separate,omitempty"`
	FileID         int64         `json:"file_id,omitempty"`
	TargetID       int64         `json:"target_id,omitempty"`
	TargetRevision int           `json:"target_revision,omitempty"`
	RefundAmount   ledger.Money  `json:"refund_amount,omitempty"`
	RefundDate     string        `json:"refund_date,omitempty"`
	ID             int64         `json:"id"`
	Revision       int           `json:"revision"`
	Action         string        `json:"action"`
	Reason         string        `json:"reason"`
	Replacement    *ledger.Draft `json:"replacement,omitempty"`
}

// Confirm records the person's explanation for the precise version reviewed.
// A correction re-evaluates the data rather than inheriting a past decision.
func (s *Store) ReviewExpense(ctx context.Context, actor int64, review ExpenseReview, today time.Time) (ledger.Entry, error) {
	var empty ledger.Entry
	review.Reason = strings.TrimSpace(review.Reason)
	if review.Reason == "" || !ledger.ValidText(review.Reason, 500) {
		return empty, errors.New("请填写 500 字以内的说明")
	}
	if (review.Action == "correct") != (review.Replacement != nil) {
		return empty, errors.New("更正时需要提交完整的替换明细")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	canReview, err := expenseAccess(ctx, tx, actor, false)
	if err != nil {
		return empty, err
	}
	// Lock the *owner* even for a delegated review. Use the same order as
	// RecordExpense so concurrent approvals cannot miss each other's totals.
	var owner int64
	if err = tx.QueryRow(ctx, `SELECT u.id FROM users u JOIN expenses e ON e.owner_id=u.id
   WHERE e.id=$1 AND (u.id=$2 OR $3) FOR NO KEY UPDATE OF u`, review.ID, actor, canReview).Scan(&owner); err != nil {
		return empty, wrapErr(err)
	}
	current, err := scanExpense(tx.QueryRow(ctx, expenseRow+` WHERE e.id=$1 AND e.owner_id=$2 FOR UPDATE OF e`, review.ID, owner))
	if err != nil {
		return empty, err
	}
	if current.Status == ledger.Voided || current.Revision != review.Revision {
		return empty, ErrConflict
	}
	if err := review.validateExtras(); err != nil {
		return empty, err
	}
	if current.RefundOf != 0 && review.Action != "void" || current.Refunded > 0 && (review.Action == "correct" || review.Action == "void") {
		return empty, ErrRefundLocked
	}
	switch review.Action {
	case "attach", "merge", "refund":
		if actor != owner {
			return empty, ErrForbidden
		}
		if review.Action == "refund" {
			return refundExpense(ctx, tx, current, review, today)
		}
		return attachProof(ctx, tx, current, review)
	case "return", "confirm":
		var changed bool
		if review.Action == "confirm" && current.Status == ledger.Pending {
			current.Checks, changed, err = recheckExpense(ctx, tx, current)
			if err != nil {
				return empty, err
			}
		}
		review.Action, err = review.ApplyPendingDecision(&current, actor, canReview, changed)
		if err != nil {
			return empty, err
		}
	case "void":
		if actor != owner {
			var admin bool
			if err = tx.QueryRow(ctx, `SELECT is_superadmin FROM users WHERE id=$1`, actor).Scan(&admin); err != nil {
				return empty, err
			}
			if !admin {
				return empty, ErrForbidden
			}
		}
		current.Status = ledger.Voided
	case "correct":
		if actor != current.OwnerID {
			return empty, ErrForbidden
		}
		original := current.Draft
		current.Draft = *review.Replacement
		if err = current.Draft.Normalize(today); err != nil {
			return empty, err
		}
		if review.RememberName {
			if err := rememberExpenseName(ctx, tx, actor, original, current.Draft); err != nil {
				return empty, err
			}
		}
		// Editing an OCR field or the purpose is not proof of payment.
		var extra []ledger.Check
		if current.FileID > 0 || current.Source == "receipt" || current.Status == ledger.Pending {
			extra = []ledger.Check{{Kind: "payment", Question: "更正已保存。请核对新明细和实际付款情况，确认后计入实付。"}}
		}
		if hasCheck(current.Checks, "returned") || hasCheck(current.Checks, "resubmitted") {
			extra = append(extra, ledger.Check{Kind: "resubmitted", Question: "已更正退回的费用，请由复核人确认实付。"})
		}
		current.Status, current.Checks, err = assessExpense(ctx, tx, actor, review.ID, current.Draft, extra)
		if err != nil {
			return empty, err
		}
	default:
		return empty, errors.New("未知的费用操作")
	}
	_, err = tx.Exec(ctx, `UPDATE expenses SET spent_on=$2,details=$3,invoice_key=NULLIF($4,''),status=$5,
 checks=$6,explanation=$7,reviewer_id=$8,revision=revision+1,updated_at=now() WHERE id=$1`,
		current.ID, current.Date, current.Draft, current.InvoiceKey(), current.Status, current.Checks, review.Reason, actor)
	if errors.Is(wrapErr(err), ErrConflict) {
		return empty, ErrDuplicateExpense
	}
	if err != nil {
		return empty, err
	}
	if current.RefundOf > 0 {
		if err = touchExpense(ctx, tx, current.RefundOf, actor, "refund"); err != nil {
			return empty, err
		}
	}
	return finishExpense(ctx, tx, current.ID, actor, review.Action)
}
