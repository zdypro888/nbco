package ledger

import (
	"fmt"
	"slices"
	"time"
)

// Present plausible originals only to their owner. A suggestion never
// transfers a document or changes the booking on its own.
func SuggestMatches(entries, history []Entry) { ReviewPlan(nil).SuggestMatches(entries, history) }

func (p ReviewPlan) SuggestMatches(entries, history []Entry) {
	if !slices.ContainsFunc(entries, func(e Entry) bool { return e.Status == Pending && e.FileID != 0 }) {
		return
	}
	type key struct {
		owner    int64
		currency string
		total    Money
		date     string
	}
	type candidate struct {
		entry                    *Entry
		invoice, merchant, title string
	}
	index := map[key][]candidate{}
	for i := range history {
		e := &history[i]
		if e.Status == Voided || e.RefundOf > 0 {
			continue
		}
		k := key{e.OwnerID, e.Currency, e.Total, e.Date}
		index[k] = append(index[k], candidate{e, e.InvoiceKey(), MatchKey(e.Merchant), MatchKey(e.Title())})
	}
	for i := range entries {
		e := &entries[i]
		if e.Status != Pending || e.FileID == 0 {
			continue
		}
		e.Matches = nil
		day, err := time.Parse(time.DateOnly, e.Date)
		if err != nil {
			continue
		}
		invoice, merchant, title := e.InvoiceKey(), MatchKey(e.Merchant), MatchKey(e.Title())
		days := p.Effective(e.Category).MatchDays
		// Prefer the closest date so expanding the window cannot crowd out an
		// exact-day candidate. Check both sides even across a month boundary.
		for distance := 0; distance <= days && len(e.Matches) < 5; distance++ {
			for offset := -distance; offset <= distance && len(e.Matches) < 5; offset += max(1, 2*distance) {
				date := day.AddDate(0, 0, offset).Format(time.DateOnly)
				for _, v := range index[key{e.OwnerID, e.Currency, e.Total, date}] {
					if v.entry.ID == e.ID || v.invoice != "" && invoice != "" && v.invoice != invoice {
						continue
					}
					if distance > 0 && !(merchant != "" && merchant == v.merchant || title != "" && title == v.title) {
						continue
					}
					e.Matches = append(e.Matches, Match{v.entry.ID, v.entry.Revision, date, v.entry.Title()})
					if len(e.Matches) == 5 {
						break
					}
				}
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
		recent := n.Quantities[2]
		if priceIncreased(n.amount, recent, n.priorCost, n.priorQty, n.priceRisePct) {
			out = append(out, fmt.Sprintf("%s本月均价 %.2f %s/%s，前 %d 个月已入账均价 %.2f %s/%s（提醒涨幅 %d%%）。", n.Trend.label(), float64(n.amount)*10/float64(recent), k.currency, n.Unit, n.HistoryMonths, float64(n.priorCost)*10/float64(n.priorQty), k.currency, n.Unit, n.priceRisePct))
		}
	}
	return out
}

// A former explanation is a hint to review, never a standing exception.
// Keep one per owner and comparable item, even on a company report.
func (p ReviewPlan) addExplanationHints(months [3]string, entries, history []Entry) {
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
	keys := func(e Entry) []comparableItem { o := observations{}; o.add(e.Draft, 0, p); return orderedKeys(o) }
	for _, e := range history {
		if e.Status != Posted || e.RefundOf > 0 || e.Explanation == "" || len(e.Items) != 1 || len(e.Date) < 7 || !slices.Contains(months[:], e.Date[:7]) {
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
