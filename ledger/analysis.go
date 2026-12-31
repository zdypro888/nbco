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
	Currency        string      `json:"currency"`
	Name            string      `json:"name"`
	Spec            string      `json:"spec,omitempty"`
	Unit            string      `json:"unit"`
	Quantities      [3]Quantity `json:"quantities"`
	Category        string      `json:"category,omitempty"`
	HistoryMonths   int         `json:"history_months"`
	PriorPeak       Quantity    `json:"prior_peak"`
	QuantityRisePct int         `json:"quantity_rise_pct"`
}
type comparableItem struct{ name, spec, unit, currency, scope string }
type observation struct {
	Trend
	amount, priorCost Money
	priorQty          Quantity
	monthly           [MaxHistoryMonths]Quantity
	priceRisePct      int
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

func (o observations) add(d Draft, age int, plan ReviewPlan) {
	scope, s := plan.resolve(d.Category)
	if age > max(2, s.HistoryMonths) {
		return
	}
	for _, item := range d.Items {
		if item.Quantity <= 0 {
			continue
		}
		unit := MatchKey(item.Unit)
		k := comparableItem{MatchKey(item.Name), comparisonSpec(item.Spec, unit), unit, d.Currency, scope}
		n := o[k]
		if n == nil {
			n = &observation{Trend: Trend{Name: item.Name, Spec: item.Spec, Unit: item.Unit, Currency: d.Currency,
				Category: plan[scope].Category, HistoryMonths: s.HistoryMonths, QuantityRisePct: s.QuantityRisePct}, priceRisePct: s.PriceRisePct}
			o[k] = n
		}
		if age <= 2 {
			n.Quantities[2-age] += item.Quantity
		}
		if age == 0 {
			n.amount += item.Amount
		} else if age <= s.HistoryMonths {
			n.priorCost += item.Amount
			n.priorQty += item.Quantity
			n.monthly[age-1] += item.Quantity
		}
	}
}

// Require every baseline month to be populated. A missing month isn't zero.
func (n *observation) trend() Trend {
	t := n.Trend
	for _, q := range n.monthly[:t.HistoryMonths] {
		if q == 0 {
			t.PriorPeak = 0
			break
		}
		t.PriorPeak = max(t.PriorPeak, q)
	}
	return t
}

func (t Trend) label() string {
	name := t.Name
	if t.Category != "" {
		name = t.Category + " · " + name
	}
	if t.Spec != "" {
		name += "（" + t.Spec + "）"
	}
	return name
}

func (t Trend) Increased() bool {
	return t.PriorPeak > 0 && 100*t.Quantities[2] >= Quantity(100+t.QuantityRisePct)*t.PriorPeak
}

func (t Trend) Reference() string {
	if t.PriorPeak == 0 {
		return ""
	}
	rise := 100 * float64(t.Quantities[2]-t.PriorPeak) / float64(t.PriorPeak)
	return fmt.Sprintf("前 %d 个月最高 %s %s，本月增加约 %.1f%%（提醒线 %d%%）", t.HistoryMonths, t.PriorPeak, t.Unit, rise, t.QuantityRisePct)
}

func (t Trend) Question(months [3]string) string {
	m := months[2]
	if period, err := time.Parse("2006-01", m); err == nil {
		m = period.Format("2006 年 1 月")
	}
	return fmt.Sprintf("%s，%s算上这笔共 %s %s。%s。请确认本月购买量变化的原因。", t.label(), m, t.Quantities[2], t.Unit, t.Reference())
}

// Compare exact weighted unit prices before formatting them for display.
// MaxEntries * MaxItems * 1e9 * (100+MaxRisePct) fits the quantity factor.
// Multiplying it by a cost requires the full 128-bit product.
func priceIncreased(cost Money, qty Quantity, priorCost Money, priorQty Quantity, rise int) bool {
	if priorQty <= 0 || qty <= 0 || priorCost <= 0 {
		return false
	}
	leftHi, leftLo := bits.Mul64(uint64(cost), 100*uint64(priorQty))
	rightHi, rightLo := bits.Mul64(uint64(priorCost), uint64(100+rise)*uint64(qty))
	return leftHi > rightHi || leftHi == rightHi && leftLo >= rightLo
}

func (p ReviewPlan) ages(period time.Time) map[string]int {
	first := time.Date(period.Year(), period.Month(), 1, 0, 0, 0, 0, time.UTC)
	count, _ := p.Bounds()
	ages := map[string]int{}
	for i := 0; i <= count; i++ {
		ages[first.AddDate(0, -i, 0).Format("2006-01")] = i
	}
	return ages
}

func (p ReviewPlan) observe(period time.Time, entries []Entry) observations {
	ages := p.ages(period)
	o := observations{}
	for _, e := range entries {
		if e.Status != Posted || e.RefundOf > 0 || len(e.Date) < 7 {
			continue
		}
		if age, ok := ages[e.Date[:7]]; ok {
			o.add(e.Draft, age, p)
		}
	}
	return o
}

// Assess uses the owner's comparable posted records. A model can ask about
// context, but it cannot turn a hunch into a historical price.
func Assess(d Draft, history []Entry) []Check { return ReviewPlan(nil).Assess(d, history) }

func (p ReviewPlan) Assess(d Draft, history []Entry) []Check {
	day, _ := time.Parse(time.DateOnly, d.Date)
	months := CalendarMonths(day)
	prior := p.observe(day, history)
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
	flags := p.compare(d, months, prior)
	return append(checks, flags.checks...)
}

type signals struct {
	checks                      []Check
	priceSample, quantitySample bool
	priceAlert, quantityAlert   bool
	priceRise, quantityRise     float64
}

// compare is shared with the read-only replay. Rounded percentages are
// descriptive statistics only, never thresholds for a booking decision.
func (p ReviewPlan) compare(d Draft, months [3]string, prior observations) signals {
	var result signals
	var checks []Check
	incoming := observations{}
	incoming.add(d, 0, p)
	for _, key := range orderedKeys(incoming) {
		item := incoming[key]
		base := prior[key]
		if base == nil {
			continue
		}
		q := base.Quantities
		n := base.priorQty + q[2]
		amount := base.priorCost + base.amount
		if n > 0 {
			result.priceSample = true
			result.priceRise = max(result.priceRise, 100*(float64(item.amount)*float64(n)/(float64(amount)*float64(item.Quantities[2]))-1))
		}
		if priceIncreased(item.amount, item.Quantities[2], amount, n, item.priceRisePct) {
			result.priceAlert = true
			avg := float64(amount) * 10 / float64(n)
			price := float64(item.amount) * 10 / float64(item.Quantities[2])
			checks = append(checks, Check{"price", fmt.Sprintf("%s这笔约 %.2f %s/%s，近期已入账均价约 %.2f %s/%s，增加约 %.1f%%（提醒线 %d%%）。请核对单价或说明差异。", item.label(), price, d.Currency, item.Unit, avg, d.Currency, item.Unit, 100*(price/avg-1), item.priceRisePct)})
		}
		trend := base.trend()
		trend.Quantities[2] += item.Quantities[2]
		if trend.PriorPeak > 0 {
			result.quantitySample = true
			result.quantityRise = max(result.quantityRise, 100*(float64(trend.Quantities[2])/float64(trend.PriorPeak)-1))
		}
		if trend.Increased() {
			result.quantityAlert = true
			checks = append(checks, Check{"quantity", trend.Question(months)})
		}
	}
	result.checks = checks
	return result
}

func orderedKeys(o observations) []comparableItem {
	keys := make([]comparableItem, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b comparableItem) int {
		for _, pair := range [][2]string{{a.currency, b.currency}, {a.name, b.name}, {a.spec, b.spec}, {a.unit, b.unit}, {a.scope, b.scope}} {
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
	Defaults    ReviewSettings     `json:"review_defaults"`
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
	return ReviewPlan(nil).Summarize(period, team, history)
}

func (p ReviewPlan) Summarize(period time.Time, team bool, history []Entry) Report {
	r := Report{Defaults: DefaultReviewSettings(), Months: CalendarMonths(period), Team: team, Entries: []Entry{}, Totals: []Total{}, Trends: []Trend{}}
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
	o := p.observe(period, history)
	r.PriceAlerts = monthlyPrices(o)
	if team {
		r.Suggestions = policySuggestions(r.Months, history)
	}
	p.addExplanationHints(r.Months, r.Entries, history)
	for _, key := range orderedKeys(o) {
		if trend := o[key].trend(); trend.Increased() {
			r.Trends = append(r.Trends, trend)
		}
	}
	return r
}
