package ledger

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// Preview contains aggregate evidence only. It can be used to ask for a
// recommendation without sending the model owners, items, notes or amounts.
type ReviewPreview struct {
	Month             string          `json:"month"`
	Category          string          `json:"category"`
	ReplaceID         int64           `json:"replace_id"`
	Current           ReviewSettings  `json:"current"`
	Proposed          *ReviewSettings `json:"proposed,omitempty"`
	Sample            int             `json:"sample"`
	PendingReceipts   int             `json:"pending_receipts"`
	PreviouslyFlagged int             `json:"previously_flagged"`
	Explained         int             `json:"explained"`
	Repeated          int             `json:"repeated_explanations"`
	Baseline          ReviewImpact    `json:"baseline"`
	Trial             *ReviewImpact   `json:"trial,omitempty"`
	Added             int             `json:"added"`
	Removed           int             `json:"removed"`
	OtherChanged      int             `json:"other_changed"`
}

type ReviewImpact struct {
	Price           ReviewMetric `json:"price"`
	Quantity        ReviewMetric `json:"quantity"`
	Flagged         int          `json:"flagged"`
	MatchedReceipts int          `json:"matched_receipts"`
}

type ReviewMetric struct {
	Comparable int     `json:"comparable"`
	Alerts     int     `json:"alerts"`
	P90Rise    float64 `json:"p90_rise_pct"`
}

func (p ReviewPlan) With(category string, s *ReviewSettings) ReviewPlan {
	if s == nil {
		return p
	}
	next := maps.Clone(p)
	if next == nil {
		next = ReviewPlan{}
	}
	next[MatchKey(category)] = Policy{Status: "active", Category: category, Settings: s}
	return next
}

// Replay by purchase date, breaking ties by registration ID. Only posted
// purchases enter each owner's running history. Suggestions are evaluated
// against currently available originals, as when opening a monthly report.
func (p ReviewPlan) Preview(month time.Time, category string, next *ReviewSettings, history []Entry) ReviewPreview {
	key := MatchKey(category)
	v := ReviewPreview{Month: month.Format("2006-01"), Category: category, ReplaceID: p[key].ID, Current: p.Effective(category), Proposed: next}
	history = slices.Clone(history)
	slices.SortFunc(history, func(a, b Entry) int {
		if c := strings.Compare(a.Date, b.Date); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	split := 0
	for split < len(history) && history[split].Date < v.Month+"-01" {
		split++
	}
	var sample []Entry
	var included []bool
	type feedback struct {
		owner          int64
		category, note string
		item           comparableItem
	}
	seen := map[feedback]bool{}
	for _, e := range history[split:] {
		if !strings.HasPrefix(e.Date, v.Month+"-") {
			break
		}
		if e.Status == Voided || e.RefundOf != 0 {
			continue
		}
		sample = append(sample, e)
		scope, _ := p.resolve(e.Category)
		match := key != "" && MatchKey(e.Category) == key || key == "" && scope == ""
		included = append(included, match)
		if !match {
			continue
		}
		v.Sample++
		if e.Status == Pending && e.FileID != 0 {
			v.PendingReceipts++
		}
		if !slices.ContainsFunc(e.Checks, func(c Check) bool { return c.Kind == "price" || c.Kind == "quantity" }) {
			continue
		}
		v.PreviouslyFlagged++
		note := MatchKey(e.Explanation)
		if e.Status != Posted || note == "" {
			continue
		}
		v.Explained++
		if len(e.Items) == 1 {
			items := observations{}
			items.add(e.Draft, 0, p)
			for k := range items {
				f := feedback{e.OwnerID, MatchKey(e.Category), note, k}
				if seen[f] {
					v.Repeated++
				}
				seen[f] = true
			}
		}
	}
	before, old := p.replay(month, history, history[:split], sample, included)
	v.Baseline = before
	if next != nil {
		after, changed := p.With(category, next).replay(month, history, history[:split], sample, included)
		v.Trial = &after
		for i, flags := range changed {
			switch {
			case !included[i]:
				// A new override can split a previously common baseline.
				if old[i] != flags {
					v.OtherChanged++
				}
			case old[i] == 0 && flags != 0:
				v.Added++
			case old[i] != 0 && flags == 0:
				v.Removed++
			}
		}
	}
	return v
}

func (plan ReviewPlan) replay(month time.Time, history, prior, sample []Entry, included []bool) (ReviewImpact, []int) {
	months := CalendarMonths(month)
	owners := map[int64]observations{}
	for _, e := range sample {
		if owners[e.OwnerID] == nil {
			owners[e.OwnerID] = observations{}
		}
	}
	ages := plan.ages(month)
	for _, e := range prior {
		o := owners[e.OwnerID]
		if o == nil || e.Status != Posted || e.RefundOf != 0 || len(e.Date) < 7 {
			continue
		}
		if age := ages[e.Date[:7]]; age != 0 {
			o.add(e.Draft, age, plan)
		}
	}
	plan.SuggestMatches(sample, history)
	var impact ReviewImpact
	var prices, quantities []float64
	flags := make([]int, len(sample))
	for i, e := range sample {
		o := owners[e.OwnerID]
		r := plan.compare(e.Draft, months, o)
		if e.Status == Posted {
			o.add(e.Draft, 0, plan)
		}
		if r.priceAlert {
			flags[i] |= 1
		}
		if r.quantityAlert {
			flags[i] |= 2
		}
		if !included[i] {
			continue
		}
		if r.priceSample {
			prices = append(prices, r.priceRise)
		}
		if r.quantitySample {
			quantities = append(quantities, r.quantityRise)
		}
		if r.priceAlert {
			impact.Price.Alerts++
		}
		if r.quantityAlert {
			impact.Quantity.Alerts++
		}
		if flags[i] != 0 {
			impact.Flagged++
		}
		if e.Status == Pending && e.FileID != 0 && len(e.Matches) > 0 {
			impact.MatchedReceipts++
		}
	}
	impact.Price.Comparable = len(prices)
	impact.Quantity.Comparable = len(quantities)
	impact.Price.P90Rise = percentile90(prices)
	impact.Quantity.P90Rise = percentile90(quantities)
	return impact, flags
}

func percentile90(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return math.Round(values[(len(values)*9-1)/10])
}
