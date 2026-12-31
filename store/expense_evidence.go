package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

// Only the actor's labels can be reused to normalize new OCR results.
// No transactions, raw files or review comments are sent to the extractor.
func (s *Store) ExpenseVocabulary(ctx context.Context, user int64) ([]string, error) {
	rows, err := s.pool.Query(ctx, `WITH recent AS (
  SELECT e.details,e.id FROM expenses e JOIN users u ON u.id=e.owner_id
  WHERE e.owner_id=$1 AND u.status='active' AND NOT u.is_worker
  AND e.status='posted' AND e.refund_of IS NULL ORDER BY e.spent_on DESC,e.id DESC LIMIT 60)
 SELECT left(concat_ws(' · ',v->>'name',v->>'spec',v->>'unit'),100) AS item
 FROM recent r CROSS JOIN LATERAL jsonb_array_elements(r.details->'items') v
 GROUP BY 1 ORDER BY count(*) DESC,max(r.id) DESC,1 LIMIT 24`, user)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type ExpenseEvent struct {
	Note   string       `json:"note,omitempty"`
	Action string       `json:"action"`
	Actor  string       `json:"actor"`
	When   time.Time    `json:"at"`
	Entry  ledger.Entry `json:"entry"`
}

func (s *Store) ExpenseHistory(ctx context.Context, user, id int64) ([]ExpenseEvent, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	team, err := expenseAccess(ctx, tx, user, false)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT x.note,x.action,u.name,x.created_at,x.snapshot FROM expense_events x
  JOIN users u ON u.id=x.actor_id JOIN expenses e ON e.id=x.expense_id
  WHERE x.expense_id=$1 AND (e.owner_id=$2 OR $3) ORDER BY x.revision DESC LIMIT 50`, id, user, team)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ExpenseEvent])
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, ErrNotFound
	}
	return events, tx.Commit(ctx)
}

// Do not grant the reviewer general access to an employee's file library.
func (s *Store) CanReadProof(ctx context.Context, user, id, file int64) bool {
	var allowed bool
	err := s.pool.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
 SELECT EXISTS(SELECT 1 FROM expenses e JOIN expense_proofs p ON e.id=p.expense_id
 JOIN users u ON u.id=$1 WHERE e.id=$2 AND p.file_id=$3 AND u.status='active'
 AND NOT u.is_worker AND (u.id=e.owner_id OR u.is_superadmin OR EXISTS(
 SELECT 1 FROM effective_active WHERE user_id=u.id AND action='review_expenses' AND target='_all')))`, user, id, file).Scan(&allowed)
	return err == nil && allowed
}

// PendingExpenseFacts checks a single revision without loading any employee
// identities, attachments, revision history or prior explanations.
func (s *Store) PendingExpenseFacts(ctx context.Context, actor, id int64, revision int, team bool) (ledger.Draft, []ledger.Check, error) {
	var d ledger.Draft
	var checks []ledger.Check
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return d, nil, err
	}
	defer tx.Rollback(ctx)
	canReview, err := expenseAccess(ctx, tx, actor, false)
	if err != nil {
		return d, nil, err
	}
	if team && !canReview {
		return d, nil, ErrForbidden
	}
	err = tx.QueryRow(ctx, `SELECT details - 'merchant' - 'invoice_no' - 'invoice_code', checks
 FROM expenses WHERE id=$1 AND (owner_id=$2 OR $3) AND revision=$4 AND status='pending' AND refund_of IS NULL`, id, actor, team, revision).Scan(&d, &checks)
	if err != nil {
		return d, nil, wrapErr(err)
	}
	return d, checks, tx.Commit(ctx)
}
