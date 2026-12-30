package ledger

import (
	"fmt"
	"time"
)

// Present plausible originals only to their owner. A suggestion never
// transfers a document or changes the booking on its own.
func SuggestMatches(entries, history []Entry) {
	type key struct {
		owner    int64
		currency string
		total    Money
	}
	index := map[key][]*Entry{}
	for i := range history {
		e := &history[i]
		if e.Status == Voided || e.RefundOf > 0 {
			continue
		}
		k := key{e.OwnerID, e.Currency, e.Total}
		index[k] = append(index[k], e)
	}
	for i := range entries {
		e := &entries[i]
		if e.Status != Pending || e.FileID == 0 {
			continue
		}
		e.Matches = nil
		day, _ := time.Parse(time.DateOnly, e.Date)
		for _, v := range index[key{e.OwnerID, e.Currency, e.Total}] {
			if v.ID == e.ID || v.InvoiceKey() != "" && e.InvoiceKey() != "" && v.InvoiceKey() != e.InvoiceKey() {
				continue
			}
			if v.Date != e.Date {
				d, _ := time.Parse(time.DateOnly, v.Date)
				if day.Sub(d).Abs() > 7*24*time.Hour || !(e.Merchant != "" && MatchKey(e.Merchant) == MatchKey(v.Merchant) || MatchKey(e.Title()) == MatchKey(v.Title())) {
					continue
				}
			}
			e.Matches = append(e.Matches, Match{v.ID, v.Revision, v.Date, v.Title()})
			if len(e.Matches) == 5 {
				break
			}
		}
	}
}

// Compare the actual monthly weighted unit price to earlier purchases.
// Total purchasing volume and cost may both rise without a unit price change.
func monthlyPrices(o observations) []string {
	var out []string
	for _, k := range orderedKeys(o) {
		n := o[k]
		oldQty := n.Quantities[0] + n.Quantities[1]
		recent := n.Quantities[2]
		oldPrice := n.amount[0] + n.amount[1]
		if oldQty > 0 && recent > 0 && priceIncreased(n.amount[2], recent, oldPrice, oldQty) {
			out = append(out, fmt.Sprintf("%s本月均价 %.2f %s/%s，前两月已入账均价 %.2f %s/%s。", n.Trend.label(), float64(n.amount[2])*10/float64(recent), k.currency, n.Unit, float64(oldPrice)*10/float64(oldQty), k.currency, n.Unit))
		}
	}
	return out
}

// A former explanation is a hint to review, never a standing exception.
// Keep one per owner and comparable item, even on a company report.
func addExplanationHints(entries, history []Entry) {
	type key struct {
		owner int64
		item  comparableItem
	}
	type prior struct {
		day  string
		id   int64
		hint string
	}
	hints := map[key]prior{}
	keys := func(e Entry) []comparableItem { o := observations{}; o.add(e.Draft, 2); return orderedKeys(o) }
	for _, e := range history {
		if e.Status != Posted || e.RefundOf > 0 || e.Explanation == "" || len(e.Items) != 1 {
			continue
		}
		relevant := false
		for _, c := range e.Checks {
			if c.Kind == "quantity" || c.Kind == "price" || c.Kind == "context" {
				relevant = true
			}
		}
		if !relevant {
			continue
		}
		for _, item := range keys(e) {
			k := key{e.OwnerID, item}
			if last := hints[k]; e.Date > last.day || e.Date == last.day && e.ID > last.id {
				hints[k] = prior{e.Date, e.ID, fmt.Sprintf("%s %s（#%d）的核对说明：%s", e.Date, e.Title(), e.ID, e.Explanation)}
			}
		}
	}
	for i, e := range entries {
		if e.Status != Pending {
			continue
		}
		for _, item := range keys(e) {
			if v := hints[key{e.OwnerID, item}]; v.hint != "" && v.day <= e.Date {
				entries[i].PriorExplanation = v.hint
				break
			}
		}
	}
}
