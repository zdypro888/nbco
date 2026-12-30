package ledger

import (
	"errors"
	"time"
)

func Today(zone *time.Location) time.Time {
	if zone == nil {
		zone = time.UTC
	}
	return time.Now().In(zone)
}

// ParsePeriod is shared by web, chat and downloads so "this month" never
// depends on the browser, worker, or database time zone.
func ParsePeriod(month, scope string, today time.Time) (time.Time, bool, error) {
	if month == "" {
		month = today.Format("2006-01")
	}
	p, err := time.Parse("2006-01", month)
	if err != nil || p.Year() < 1901 || month > today.Format("2006-01") {
		return time.Time{}, false, errors.New("请用 YYYY-MM 选择不晚于本月的月份")
	}
	if scope != "" && scope != "mine" && scope != "team" {
		return time.Time{}, false, errors.New("请选择个人或公司范围")
	}
	return p, scope == "team", nil
}

func (r Report) ScopeLabel() string {
	if r.Team {
		return "全公司"
	}
	return "个人"
}

func (r Report) Filename() string {
	return r.ScopeLabel() + "费用月报-" + r.Months[2] + ".xlsx"
}
