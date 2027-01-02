package tools

import (
	"strings"
	"testing"
	"time"
)

func TestUsageDayStartFollowsBusinessCalendar(t *testing.T) {
	for _, tc := range []struct{ zone, now, midnight string }{
		{"Asia/Tokyo", "2026-12-22T14:59:59Z", "2026-12-21T15:00:00Z"},
		{"Asia/Tokyo", "2026-12-22T15:00:00Z", "2026-12-22T15:00:00Z"},
		{"Asia/Tokyo", "2026-12-23T03:00:00Z", "2026-12-22T15:00:00Z"},
		{"America/New_York", "2026-03-08T19:00:00Z", "2026-03-08T05:00:00Z"},
		{"America/New_York", "2026-11-01T19:00:00Z", "2026-11-01T04:00:00Z"},
		{"", "2026-11-01T19:00:00Z", "2026-11-01T00:00:00Z"},
	} {
		var zone *time.Location
		var err error
		if tc.zone != "" {
			zone, err = time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
		}
		now, err := time.Parse(time.RFC3339, tc.now)
		if err != nil {
			t.Fatal(err)
		}
		got := usageDayStart(now, zone).UTC().Format(time.RFC3339)
		if got != tc.midnight {
			t.Errorf("%s on %s: got %s want %s", tc.zone, tc.now, got, tc.midnight)
		}
	}
}

func TestUsageReportKeepsHistoricalTotalsAndSeparatesRoutes(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "owner", true)
	ctx := t.Context()
	zone, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, zone)
	midnight := time.Date(2026, 12, 23, 0, 0, 0, 0, zone)
	_, err = s.Pool().Exec(ctx, `INSERT INTO ai_usage (user_id,kind,model,input_tokens,output_tokens,created_at)
        VALUES($1,'telegram','same-model',20,10,$2),($1,'telegram','same-model',3,2,$3)`, u.ID, midnight.Add(-time.Second), midnight)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Pool().Exec(ctx, `INSERT INTO ai_usage(user_id,kind,model,route,phase,reason,input_tokens,output_tokens,created_at)
        VALUES ($1,'telegram','same-model','codex','main','',7,4,$2),
               ($1,'telegram','same-model','api','repair','output_limit',3,2,$2),
               ($1,'memory_miner','same-model','api','background','',2,2,$2),
               ($1,'telegram','same-model','api','main','quota_retry',10,5,$2)`, u.ID, midnight.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got, err := usageReport(ctx, Deps{Store: s, TZ: zone}, now.UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Asia/Tokyo", "今天：5 次", "输入 25 / 输出 15", "近7天：6 次", "输入 45 / 输出 25", "Codex", "API", "答复整理", "未归因", "记忆提取", "额度复核"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
}
