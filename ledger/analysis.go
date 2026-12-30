package ledger

import (
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strings"
	"time"
)

// CalendarMonths returns the two comparable months and the selected month,
// oldest first. Anchoring on day one also works for 29–31 day month ends.
func CalendarMonths(period time.Time) [3]string {
	first := time.Date(period.Year(), period.Month(), 1, 0, 0, 0, 0, period.Location())
	return [3]string{first.AddDate(0, -2, 0).Format("2006-01"), first.AddDate(0, -1, 0).Format("2006-01"), first.Format("2006-01")}
}

type Trend struct {
	Currency   string      `json:"currency"`
	Name       string      `json:"name"`
	Spec       string      `json:"spec,omitempty"`
	Unit       string      `json:"unit"`
	Quantities [3]Quantity `json:"quantities"`
}
type comparableItem struct{ name, spec, unit, currency string }
type observation struct {
	Trend
	amount [3]Money
}
type observations map[comparableItem]*observation

// A pack size can be printed as "500 ml × 24" or typed as "500ML*24".
// Preserve both factors and the unit. Never infer a pack-to-piece ratio.
var packSigns = strings.NewReplacer("×", "x", "*", "x", "✕", "x")

// Join two explicit ratios only when the inner units agree and the outer
// unit is the one purchased. Leave missing units, extra terms, conversions
// and the original display text alone.
var perPiece = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?\pL+)/(\pL+)$`)
var perPack = regexp.MustCompile(`^([1-9][0-9]*)(\pL+)/(\pL+)$`)

func comparisonSpec(spec, unit string) string {
	key := packSigns.Replace(MatchKey(spec))
	if unit == "" || strings.Count(key, "/") != 2 {
		return key
	}
	first, second, ok := strings.Cut(strings.ReplaceAll(key, ";", ","), ",")
	if !ok {
		return key
	}
	if strings.HasSuffix(first, "/"+unit) {
		first, second = second, first
	}
	piece, pack := perPiece.FindStringSubmatch(first), perPack.FindStringSubmatch(second)
	if piece == nil || pack == nil || piece[2] != pack[2] || pack[3] != unit || piece[2] == unit {
		return key
	}
	return piece[1] + "x" + second
}

func (o observations) add(d Draft, index int) {
	for _, item := range d.Items {
		if item.Quantity <= 0 {
			continue
		}
		unit := MatchKey(item.Unit)
		k := comparableItem{MatchKey(item.Name), comparisonSpec(item.Spec, unit), unit, d.Currency}
		if o[k] == nil {
			o[k] = &observation{Trend: Trend{Name: item.Name, Spec: item.Spec, Unit: item.Unit, Currency: d.Currency}}
		}
		o[k].Quantities[index] += item.Quantity
		o[k].amount[index] += item.Amount
	}
}
func (t Trend) label() string {
	if t.Spec == "" {
		return t.Name
	}
	return t.Name + "（" + t.Spec + "）"
}

// Flag a material change relative to both complete calendar months. A
// missing month is not a zero. We compare purchases, not inferred consumption.
func (t Trend) Increased() bool {
	q := t.Quantities
	return q[0] > 0 && q[1] > 0 && 2*q[2] >= 3*max(q[0], q[1])
}
func (t Trend) Question(months [3]string) string {
	q := t.Quantities
	for i, m := range months {
		if period, err := time.Parse("2006-01", m); err == nil {
			months[i] = period.Format("1 月")
			if i == 0 || period.Month() == time.January {
				months[i] = period.Format("2006 年 1 月")
			}
		}
	}
	return fmt.Sprintf("%s，%s买了 %s %s，%s买了 %s %s，%s算上这笔共 %s %s。是提前备货、使用人数增加，还是数量需要更正？", t.label(), months[0], q[0], t.Unit, months[1], q[1], t.Unit, months[2], q[2], t.Unit)
}

// Compare two unit prices at the 50% boundary by cross multiplication.
// Three months of exact totals times thousandth-units can exceed 64 bits.
func priceIncreased(cost Money, qty Quantity, priorCost Money, priorQty Quantity) bool {
	leftHi, leftLo := bits.Mul64(2*uint64(cost), uint64(priorQty))
	rightHi, rightLo := bits.Mul64(3*uint64(priorCost), uint64(qty))
	return leftHi > rightHi || leftHi == rightHi && leftLo >= rightLo
}

func observe(months [3]string, entries []Entry) observations {
	o := observations{}
	for _, e := range entries {
		if e.Status != Posted || e.RefundOf > 0 || len(e.Date) < 7 {
			continue
		}
		if i := slices.Index(months[:], e.Date[:7]); i >= 0 {
			o.add(e.Draft, i)
		}
	}
	return o
}

// Assess uses the owner's comparable posted records. A model can ask about
// context, but it cannot turn a hunch into a historical price.
func Assess(d Draft, history []Entry) []Check {
	day, _ := time.Parse(time.DateOnly, d.Date)
	months := CalendarMonths(day)
	prior := observe(months, history)
	var checks []Check
	invoice := d.InvoiceKey()
	if d.InvoiceNo != "" && invoice == "" {
		checks = append(checks, Check{"invoice", "仅凭这个短票号无法排除重复，请核对开票方和票号。可在更正明细中补充商家或发票代码。"})
	}
	for _, e := range history {
		if e.Status == Voided || e.RefundOf > 0 || e.Date != d.Date || e.Total != d.Total || e.Currency != d.Currency {
			continue
		}
		if other := e.InvoiceKey(); invoice != "" && other != "" && invoice != other {
			continue
		}
		if (d.Merchant != "" && MatchKey(d.Merchant) == MatchKey(e.Merchant)) || MatchKey(d.Items[0].Name) == MatchKey(e.Items[0].Name) {
			checks = append(checks, Check{"similar", fmt.Sprintf("同一天的记录 #%d 也是 %s %s，是否为另一笔消费？", e.ID, d.Currency, d.Total)})
			break
		}
	}
	incoming := observations{}
	incoming.add(d, 2)
	for _, key := range orderedKeys(incoming) {
		item := incoming[key]
		base := prior[key]
		if base == nil {
			continue
		}
		q := base.Quantities
		n := q[0] + q[1] + q[2]
		amount := base.amount[0] + base.amount[1] + base.amount[2]
		if priceIncreased(item.amount[2], item.Quantities[2], amount, n) {
			avg := float64(amount) * 10 / float64(n)
			price := float64(item.amount[2]) * 10 / float64(item.Quantities[2])
			checks = append(checks, Check{"price", fmt.Sprintf("%s这笔约 %.2f %s/%s，近期已入账均价约 %.2f %s/%s。请核对数量和规格，或说明价格偏高的原因。", item.label(), price, d.Currency, item.Unit, avg, d.Currency, item.Unit)})
		}
		trend := base.Trend
		trend.Quantities[2] += item.Quantities[2]
		if trend.Increased() {
			checks = append(checks, Check{"quantity", trend.Question(months)})
		}
	}
	return checks
}

func orderedKeys(o observations) []comparableItem {
	keys := make([]comparableItem, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b comparableItem) int {
		for _, pair := range [][2]string{{a.currency, b.currency}, {a.name, b.name}, {a.spec, b.spec}, {a.unit, b.unit}} {
			if v := strings.Compare(pair[0], pair[1]); v != 0 {
				return v
			}
		}
		return 0
	})
	return keys
}

type Total struct {
	Currency   string           `json:"currency"`
	Posted     Money            `json:"posted"`
	Pending    Money            `json:"pending"`
	Categories map[string]Money `json:"categories"`
}
type Report struct {
	Aliases     []ExpenseAlias     `json:"aliases,omitempty"`
	Policies    []Policy           `json:"policies,omitempty"`
	Suggestions []PolicySuggestion `json:"policy_suggestions,omitempty"`
	PriceAlerts []string           `json:"price_alerts,omitempty"`
	CanReview   bool               `json:"can_review"`
	Months      [3]string          `json:"months"`
	Team        bool               `json:"team"`
	Entries     []Entry            `json:"entries"`
	Totals      []Total            `json:"totals"`
	Trends      []Trend            `json:"trends"`
	Posted      int                `json:"posted"`
	Pending     int                `json:"pending"`
	Voided      int                `json:"voided"`
}

func Summarize(period time.Time, team bool, history []Entry) Report {
	r := Report{Months: CalendarMonths(period), Team: team, Entries: []Entry{}, Totals: []Total{}, Trends: []Trend{}}
	positions := map[string]int{}
	for _, e := range history {
		if !strings.HasPrefix(e.Date, r.Months[2]+"-") {
			continue
		}
		r.Entries = append(r.Entries, e)
		if e.Status == Voided {
			r.Voided++
			continue
		}
		i, ok := positions[e.Currency]
		if !ok {
			i = len(r.Totals)
			positions[e.Currency] = i
			r.Totals = append(r.Totals, Total{Currency: e.Currency, Categories: map[string]Money{}})
		}
		t := &r.Totals[i]
		if e.Status == Pending {
			r.Pending++
			t.Pending += e.Total
			continue
		}
		r.Posted++
		t.Posted += e.SignedTotal()
		t.Categories[e.Category] += e.SignedTotal()
	}
	slices.SortFunc(r.Totals, func(a, b Total) int { return strings.Compare(a.Currency, b.Currency) })
	o := observe(r.Months, history)
	r.PriceAlerts = monthlyPrices(o)
	if team {
		r.Suggestions = policySuggestions(r.Months, history)
	}
	addExplanationHints(r.Entries, history)
	for _, key := range orderedKeys(o) {
		if trend := o[key].Trend; trend.Increased() {
			r.Trends = append(r.Trends, trend)
		}
	}
	return r
}
