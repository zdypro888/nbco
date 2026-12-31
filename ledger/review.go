package ledger

import (
	"encoding/json"
	"errors"
)

const (
	MaxHistoryMonths = 12
	MaxMatchDays     = 90
	MaxRisePct       = 1000
)

// Rise percentages are increments. 50 means at least 1.5 times the reference.
// A zero-day window deliberately limits suggestions to the same calendar day.
type ReviewSettings struct {
	PriceRisePct    int `json:"price_rise_pct"`
	QuantityRisePct int `json:"quantity_rise_pct"`
	HistoryMonths   int `json:"history_months"`
	MatchDays       int `json:"match_days"`
}

func DefaultReviewSettings() ReviewSettings {
	return ReviewSettings{PriceRisePct: 50, QuantityRisePct: 50, HistoryMonths: 2, MatchDays: 7}
}

func (s ReviewSettings) Validate() error {
	if s.PriceRisePct < 1 || s.PriceRisePct > MaxRisePct || s.QuantityRisePct < 1 || s.QuantityRisePct > MaxRisePct ||
		s.HistoryMonths < 1 || s.HistoryMonths > MaxHistoryMonths || s.MatchDays < 0 || s.MatchDays > MaxMatchDays {
		return errors.New("单价和数量涨幅须为 1–1000%，对比期 1–12 个月，补票范围 0–90 天")
	}
	return nil
}

func (s *ReviewSettings) UnmarshalJSON(data []byte) error {
	var fields map[string]*int
	if err := json.Unmarshal(data, &fields); err != nil || len(fields) != 4 || fields["price_rise_pct"] == nil || fields["quantity_rise_pct"] == nil || fields["history_months"] == nil || fields["match_days"] == nil {
		return errors.New("核对策略需要完整的四个整数参数")
	}
	v := ReviewSettings{*fields["price_rise_pct"], *fields["quantity_rise_pct"], *fields["history_months"], *fields["match_days"]}
	if err := v.Validate(); err != nil {
		return err
	}
	*s = v
	return nil
}

// ReviewPlan is a snapshot of published numeric policies. Text requirements
// remain additive and are checked separately, even for an overridden category.
type ReviewPlan map[string]Policy

func PublishedPlan(policies []Policy) ReviewPlan {
	p := ReviewPlan{}
	for _, v := range policies {
		if v.Status == "active" && v.Settings != nil {
			p[MatchKey(v.Category)] = v
		}
	}
	return p
}

// Configuring a category separates its comparison pool from the fallback
// pool. Without overrides, identical purchases retain their existing history.
func (p ReviewPlan) resolve(category string) (string, ReviewSettings) {
	key := MatchKey(category)
	if v, ok := p[key]; ok {
		return key, *v.Settings
	}
	if v, ok := p[""]; ok {
		return "", *v.Settings
	}
	return "", DefaultReviewSettings()
}

func (p ReviewPlan) Effective(category string) ReviewSettings {
	_, s := p.resolve(category)
	return s
}

// Always keep three visible calendar columns for the monthly chart.
func (p ReviewPlan) Bounds() (months, days int) {
	base := p.Effective("")
	months, days = max(2, base.HistoryMonths), base.MatchDays
	for _, v := range p {
		months = max(months, v.Settings.HistoryMonths)
		days = max(days, v.Settings.MatchDays)
	}
	return
}
