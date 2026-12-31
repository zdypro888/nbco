package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReviewSettingsRequireExplicitValues(t *testing.T) {
	for _, bad := range []string{
		`{"price_rise_pct":5,"quantity_rise_pct":1,"history_months":1}`,
		`{"price_rise_pct":5,"quantity_rise_pct":1,"history_months":1,"match_days":null}`,
		`{"price_rise_pct":0,"quantity_rise_pct":1,"history_months":1,"match_days":7}`,
		`{"price_rise_pct":20,"quantity_rise_pct":1001,"history_months":1,"match_days":7}`,
		`{"price_rise_pct":20,"quantity_rise_pct":3,"history_months":13,"match_days":7}`,
		`{"price_rise_pct":20,"quantity_rise_pct":3,"history_months":1,"match_days":91}`,
		`{"price_rise_pct":20,"quantity_rise_pct":3,"history_months":1,"match_days":0,"publish":true}`,
	} {
		var s ReviewSettings
		if json.Unmarshal([]byte(bad), &s) == nil {
			t.Error(bad)
		}
	}
	var s ReviewSettings
	if err := json.Unmarshal([]byte(`{"price_rise_pct":1,"quantity_rise_pct":1000,"history_months":12,"match_days":0}`), &s); err != nil || s.MatchDays != 0 {
		t.Fatal(err, s)
	}
}

func TestReviewComparisonPoolsAndExactBoundaries(t *testing.T) {
	period := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	scope := ReviewSettings{25, 100, 3, 0}
	global := ReviewSettings{10, 10, 1, 30}
	p := PublishedPlan([]Policy{{Status: "draft", Category: "办公", Settings: &scope}, {Status: "active", Settings: &global}, {Status: "active", Category: "日 用品", Settings: &scope}})
	if p.Effective("办公") != global || p.Effective("日用 品") != scope {
		t.Fatal(p)
	}
	if m, d := p.Bounds(); m != 3 || d != 30 {
		t.Fatal(m, d)
	}
	if priceIncreased(124, 1000, 100, 1000, 25) || !priceIncreased(125, 1000, 100, 1000, 25) || !priceIncreased(999_999_999_900_000, 1_000_000_000_000, 999_999_999_900_000, 11_000_000_000_000, 1000) {
		t.Fatal("comparison precision")
	}
	prior := []Entry{purchase("2026-10-21", 2, 200), purchase("2026-11-30", 2, 200), purchase("2026-12-31", 2, 200)}
	current := purchase("2027-01-31", 4, 500)
	if c := p.Assess(current.Draft, prior); len(c) != 2 || c[0].Kind != "price" || !strings.Contains(c[1].Question, "前 3 个月最高 2 箱") {
		t.Fatal(c)
	}
	if c := p.Assess(current.Draft, prior[1:]); len(c) != 1 || c[0].Kind != "price" {
		t.Fatal(c)
	}
	other := purchase("2026-12-20", 100, 900000)
	other.Category = "办公"
	prior = append(prior, other)
	r := p.Summarize(period, true, append(prior, current))
	if len(r.Trends) != 1 || r.Trends[0].Category != "日 用品" || r.Trends[0].PriorPeak != 2000 || len(r.PriceAlerts) != 1 {
		t.Fatal(r)
	}
	otherCurrent := purchase("2027-01-01", 110, 1089000)
	otherCurrent.Category = "办公"
	if c := p.Assess(otherCurrent.Draft, prior); len(c) != 2 {
		t.Fatal(c)
	}
	if c := p.Assess(current.Draft, prior[3:]); len(c) > 0 {
		t.Fatal(c)
	}
	if c := Assess(current.Draft, prior[:3]); len(c) != 1 || c[0].Kind != "quantity" {
		t.Fatal(c)
	}
}

func TestReviewReplayPrivacyAndMatchBoundaries(t *testing.T) {
	period := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	a, b := purchase("2026-12-31", 2, 200), purchase("2027-01-01", 3, 375)
	c, d := purchase("2027-01-12", 2, 200), purchase("2027-01-18", 2, 200)
	prior := []Entry{d, a, c, b}
	for i := range prior {
		prior[i].ID = int64(i + 1)
		prior[i].OwnerID = 99
		prior[i].Owner = "private staff"
	}
	prior[0].OwnerID = 100
	prior[2].Status = Pending
	prior[2].FileID = 44
	prior[3].Status = Pending
	v := ReviewPlan(nil).Preview(period, "", &ReviewSettings{25, 50, 1, 12}, prior)
	if v.Sample != 3 || v.Baseline.Price.Comparable != 2 || v.Baseline.Flagged != 0 || v.Baseline.MatchedReceipts != 0 ||
		v.Trial.Flagged != 1 || v.Trial.Price.Alerts != 1 || v.Trial.Quantity.Alerts != 1 || v.Trial.MatchedReceipts != 1 ||
		v.Added != 1 || v.Removed != 0 || prior[2].Matches != nil || prior[0].ID != 1 {
		t.Fatal(v, *v.Trial)
	}
	for i := range prior {
		prior[i].Checks = []Check{{Kind: "price"}}
		prior[i].Status = Posted
		prior[i].Explanation = "private memo"
	}
	v = ReviewPlan(nil).Preview(period, "", nil, prior)
	if v.Repeated != 1 || v.Explained != 3 || v.PreviouslyFlagged != 3 || v.Trial != nil {
		t.Fatal(v)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "饮用水") {
		t.Fatal(string(raw))
	}
}

func TestReviewOriginalSuggestionsStayScoped(t *testing.T) {
	e := purchase("2027-01-01", 1, 100)
	e.Status = Pending
	e.ID = 1
	e.OwnerID = 11
	e.FileID = 10
	e.InvoiceNo = "12345678901234567890"
	v := e
	v.ID = 2
	v.FileID = 0
	v.Status = Posted
	v.Date = "2026-12-31"
	other := v
	other.ID = 3
	other.OwnerID++
	conflict := v
	conflict.ID = 4
	conflict.InvoiceNo = "22345678901234567890"
	same := v
	same.ID = 5
	same.Date = e.Date
	later := v
	later.ID = 6
	later.Date = "2027-01-03"
	history := []Entry{v, other, conflict, later, same}
	rows := []Entry{e}
	for days, want := range map[int]int{0: 1, 1: 2, 2: 3} {
		p := ReviewPlan(nil).With("日用品", &ReviewSettings{10, 10, 1, days})
		p.SuggestMatches(rows, history)
		if got := rows[0].Matches; len(got) != want || got[0].ID != 5 {
			t.Fatal(days, got)
		}
	}
}
