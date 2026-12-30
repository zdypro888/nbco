package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

var ErrExpensePolicyLimit = errors.New("费用制度数量已达上限，请先处理现有草稿或停用旧制度")

type ExpensePolicyDraft struct {
	Category    string `json:"category"`
	Body        string `json:"body"`
	RequireNote bool   `json:"require_note"`
}

// Do not attach proposal attribution or unpublished language to personal
// reports, receipt extraction or an employee's payment prompt.
func expensePolicies(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, team bool) ([]ledger.Policy, error) {
	rows, err := q.Query(ctx, `SELECT p.id,p.category,p.body,p.require_note,p.status,CASE WHEN $1 THEN u.name ELSE '' END
 FROM expense_policies p JOIN users u ON u.id=p.proposed_by
 WHERE p.status='active' OR ($1 AND p.status='draft') ORDER BY p.id DESC`, team)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ledger.Policy])
}

func (s *Store) ProposeExpensePolicy(ctx context.Context, user int64, d ExpensePolicyDraft) (int64, error) {
	d.Body = strings.TrimSpace(d.Body)
	d.Category = strings.TrimSpace(d.Category)
	if !ledger.ValidText(d.Body, 240) || d.Body == "" || !ledger.ValidText(d.Category, 32) {
		return 0, ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	allowed, err := expenseAccess(ctx, tx, user, true)
	if err != nil {
		return 0, err
	}
	if !allowed {
		return 0, ErrForbidden
	}
	if _, err = tx.Exec(ctx, "LOCK TABLE expense_policies IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO expense_policies (proposed_by,category,body,require_note)
 SELECT $1,$2,$3,$4 WHERE (SELECT count(*) FROM expense_policies WHERE status='draft')<32
 RETURNING id`, user, d.Category, d.Body, d.RequireNote).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrExpensePolicyLimit
	}
	if err != nil {
		return 0, wrapErr(err)
	}
	return id, tx.Commit(ctx)
}

// Publication, rejection and retirement are not exposed as model tools.
func (s *Store) DecideExpensePolicy(ctx context.Context, user, id int64, action string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var admin bool
	if err = tx.QueryRow(ctx, `SELECT is_superadmin AND NOT is_worker AND status='active' FROM users WHERE id=$1 FOR NO KEY UPDATE`, user).Scan(&admin); err != nil {
		return wrapErr(err)
	}
	if !admin {
		return ErrForbidden
	}
	if _, err = tx.Exec(ctx, "LOCK TABLE expense_policies IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	var query string
	args := []any{user, id}
	switch action {
	case "publish", "reject":
		state := "rejected"
		if action == "publish" {
			var n int
			if err = tx.QueryRow(ctx, "SELECT count(*) FROM expense_policies WHERE status='active'").Scan(&n); err != nil {
				return err
			}
			if n >= 16 {
				return ErrExpensePolicyLimit
			}
			state = "active"
		}
		query = `UPDATE expense_policies SET reviewed_by=$1,reviewed_at=now(),status=$3 WHERE id=$2 AND status='draft'`
		args = append(args, state)
	case "retire":
		query = `UPDATE expense_policies SET retired_by=$1,retired_at=now(),status='retired' WHERE id=$2 AND status='active'`
	default:
		return ErrConflict
	}
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}
