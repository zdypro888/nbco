package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

var ErrExpensePolicyLimit = errors.New("费用制度数量已达上限，请先处理现有草稿或停用旧制度")

type ExpensePolicyDraft struct {
	Category    string                 `json:"category"`
	Body        string                 `json:"body"`
	RequireNote bool                   `json:"require_note"`
	Settings    *ledger.ReviewSettings `json:"settings,omitempty"`
}

// Do not attach proposal attribution or unpublished language to personal
// reports, receipt extraction or an employee's payment prompt.
func expensePolicies(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, team bool) ([]ledger.Policy, error) {
	rows, err := q.Query(ctx, `SELECT p.id,p.category,p.body,p.require_note,p.status,CASE WHEN $1 THEN u.name ELSE '' END,p.settings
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
	var scope *string
	if d.Settings != nil {
		key := ledger.MatchKey(d.Category)
		if d.RequireNote || d.Settings.Validate() != nil || d.Category != "" && key == "" {
			return 0, ErrConflict
		}
		scope = &key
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
	err = tx.QueryRow(ctx, `INSERT INTO expense_policies (proposed_by,category,body,require_note,settings,scope_key)
 SELECT $1,$2,$3,$4,$5::jsonb,$6 WHERE (SELECT count(*) FROM expense_policies WHERE status='draft')<32
 RETURNING id`, user, d.Category, d.Body, d.RequireNote, d.Settings, scope).Scan(&id)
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
	return s.DecideExpensePolicyReplacing(ctx, user, id, action, nil)
}

// A numeric publication names the active rule seen in the preview. A
// concurrent publication invalidates the choice instead of being overwritten.
func (s *Store) DecideExpensePolicyReplacing(ctx context.Context, user, id int64, action string, replaceID *int64) error {
	if replaceID != nil && (action != "publish" || *replaceID < 0) {
		return ErrConflict
	}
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
			var numeric bool
			var current int64
			err = tx.QueryRow(ctx, `SELECT d.settings IS NOT NULL,coalesce(live.id,0)
      FROM expense_policies d LEFT JOIN expense_policies live ON live.scope_key=d.scope_key AND live.status='active'
      WHERE d.id=$1 AND d.status='draft'`, id).Scan(&numeric, &current)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			}
			if err != nil {
				return err
			}
			if numeric != (replaceID != nil) || numeric && current != *replaceID {
				return ErrConflict
			}
			if current != 0 {
				if _, err = tx.Exec(ctx, `UPDATE expense_policies SET retired_by=$1,retired_at=now(),status='retired' WHERE id=$2`, user, current); err != nil {
					return err
				}
			}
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

func (s *Store) PreviewExpensePolicy(ctx context.Context, actor int64, month time.Time, category string, settings *ledger.ReviewSettings) (ledger.ReviewPreview, error) {
	var zero ledger.ReviewPreview
	category = strings.TrimSpace(category)
	if !ledger.ValidText(category, 32) || category != "" && ledger.MatchKey(category) == "" || settings != nil && settings.Validate() != nil {
		return zero, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	allowed, err := expenseAccess(ctx, tx, actor, false)
	if err != nil {
		return zero, err
	}
	if !allowed {
		return zero, ErrForbidden
	}
	rules, err := expensePolicies(ctx, tx, false)
	if err != nil {
		return zero, err
	}
	plan := ledger.PublishedPlan(rules)
	months, days := plan.Bounds()
	if settings != nil {
		months = max(months, settings.HistoryMonths)
		days = max(days, settings.MatchDays)
	}
	history, err := expenseHistory(ctx, tx, 0, 0, month, months, days)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(ctx); err != nil {
		return zero, err
	}
	return plan.Preview(month, category, settings, history), nil
}
