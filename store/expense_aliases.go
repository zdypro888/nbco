package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ledger"
)

var ErrExpenseAlias = errors.New("仅可记住单一品项、同规格、单位和币种的改名。请先移除冲突的旧映射，最多保留 100 项。")

func expenseAliases(ctx context.Context, tx pgx.Tx, owner int64) ([]ledger.ExpenseAlias, error) {
	rows, err := tx.Query(ctx, `SELECT id,name,canonical,spec,unit,currency FROM expense_aliases WHERE owner_id=$1 ORDER BY id DESC`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ledger.ExpenseAlias])
}

func sameProduct(a ledger.ExpenseAlias, item ledger.Item, currency string) bool {
	return currency == a.Currency && ledger.MatchKey(a.Spec) == ledger.MatchKey(item.Spec) && ledger.MatchKey(a.Unit) == ledger.MatchKey(item.Unit)
}

// Caller holds the same owner lock as registration. Only an explicit rename
// creates an alias. Refuse A→B→C and A→B→A so order cannot change a result.
func rememberExpenseName(ctx context.Context, tx pgx.Tx, owner int64, old, newDraft ledger.Draft) error {
	if len(old.Items) != 1 || len(newDraft.Items) != 1 {
		return ErrExpenseAlias
	}
	before, after := old.Items[0], newDraft.Items[0]
	a := ledger.ExpenseAlias{Name: before.Name, Canonical: after.Name, Spec: before.Spec, Unit: before.Unit, Currency: old.Currency}
	from, to := ledger.MatchKey(a.Name), ledger.MatchKey(a.Canonical)
	if from == to || a.Unit == "" || !sameProduct(a, after, newDraft.Currency) {
		return ErrExpenseAlias
	}
	items, err := expenseAliases(ctx, tx, owner)
	if err != nil {
		return err
	}
	for _, x := range items {
		if !sameProduct(x, before, old.Currency) {
			continue
		}
		if ledger.MatchKey(x.Name) == from && ledger.MatchKey(x.Canonical) == to {
			return nil
		}
		if ledger.MatchKey(x.Name) == from || ledger.MatchKey(x.Name) == to || ledger.MatchKey(x.Canonical) == from {
			return ErrExpenseAlias
		}
	}
	if len(items) >= 100 {
		return ErrExpenseAlias
	}
	_, err = tx.Exec(ctx, `INSERT INTO expense_aliases(owner_id,name,canonical,spec,unit,currency) VALUES($1,$2,$3,$4,$5,$6)`, owner, a.Name, a.Canonical, a.Spec, a.Unit, a.Currency)
	return err
}

func applyExpenseNames(ctx context.Context, tx pgx.Tx, owner int64, d *ledger.Draft) (string, error) {
	entries, err := expenseAliases(ctx, tx, owner)
	if err != nil || len(entries) == 0 {
		return "", err
	}
	d.Items = slices.Clone(d.Items)
	var renames []string
	for i, item := range d.Items {
		for _, x := range entries {
			if sameProduct(x, item, d.Currency) && ledger.MatchKey(x.Name) == ledger.MatchKey(item.Name) {
				renames = append(renames, item.Name+" → "+x.Canonical)
				d.Items[i].Name = x.Canonical
				break
			}
		}
	}
	if len(renames) == 0 {
		return "", nil
	}
	return "按个人品名记录统一名称 · " + strings.Join(renames, "、"), nil
}

func (s *Store) ForgetExpenseAlias(ctx context.Context, user, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM expense_aliases a USING users u WHERE a.id=$2 AND a.owner_id=$1
 AND u.id=a.owner_id AND u.status='active' AND NOT u.is_worker`, user, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}
