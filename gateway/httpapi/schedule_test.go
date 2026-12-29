package httpapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
)

func TestScheduleTelegramFailureIsPersonal(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	ctx := t.Context()
	sc, err := db.CreateSchedule(ctx, &store.Schedule{
		Kind: store.ScheduleOnce, UserID: member.ID, Target: fmt.Sprint(member.ID),
		CreatedBy: boss.ID, Message: "共享提醒", FireAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	const blocked = "Forbidden: bot was blocked by the user"
	insert := func(generation, receiptUser int64, status, cause string) {
		t.Helper()
		_, err := db.Pool().Exec(ctx, `
			WITH d AS (
			 INSERT INTO schedule_deliveries(schedule_id,user_id,occurrence_at,occurrence_generation,mode,message,status)
			 VALUES ($1,$2,now(),$3,'message','demo',$4) RETURNING id
			)
			INSERT INTO notification_deliveries(delivery_key,user_id,content_hash,status,last_error)
			SELECT 'schedule-delivery:' || d.id, $5, 'hash', $4, $6 FROM d`,
			sc.ID, member.ID, generation, status, receiptUser, cause)
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(c teamClient, status, issue string) {
		t.Helper()
		body := c.request("GET", fmt.Sprintf("/api/schedules?q=%%23%d", sc.ID), "", "", 200)
		var page struct {
			Rows []struct {
				Status string `json:"last_delivery"`
				Issue  string `json:"last_delivery_issue"`
			} `json:"schedules"`
		}
		if json.Unmarshal([]byte(body), &page) != nil || len(page.Rows) != 1 ||
			page.Rows[0].Status != status || page.Rows[0].Issue != issue || strings.Contains(body, "Forbidden") {
			t.Fatalf("unexpected receipt %s", body)
		}
	}
	insert(1, boss.ID, "failed", blocked)
	check(user, "failed", "")
	insert(2, member.ID, "failed", "Forbidden: insufficient permissions")
	check(user, "failed", "")
	insert(3, member.ID, "failed", blocked)
	check(user, "failed", "telegram_blocked")
	check(admin, "", "")
	rows, err := db.SchedulePage(ctx, member.ID, false, "active", fmt.Sprintf("#%d", sc.ID), 1, 0)
	if err != nil || len(rows) != 1 || schedulesJSON(rows, false)[0].DeliveryIssue != "" {
		t.Fatalf("private issue exposed in delegated view: %v", err)
	}
	insert(4, member.ID, "delivered", "")
	check(user, "delivered", "")
	personal := []store.ScheduleView{{LastDelivery: "suppressed", DeliveryIssue: "telegram_blocked"}}
	if schedulesJSON(personal, true)[0].DeliveryIssue != "telegram_blocked" || schedulesJSON(personal, false)[0].DeliveryIssue != "" {
		t.Fatal("only the recipient can see why a reminder was skipped")
	}
}

func TestWebScheduleLifecycle(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	ctx := t.Context()
	type page struct {
		Rows       []scheduleJSON `json:"schedules"`
		More       bool           `json:"has_more"`
		TimeZone   string         `json:"timezone"`
		ServerTime time.Time      `json:"server_time"`
	}
	list := func(c teamClient, params string) page {
		t.Helper()
		raw := c.request("GET", "/api/schedules?"+params, "", "", 200)
		var p page
		if err := json.Unmarshal([]byte(raw), &p); err != nil || p.TimeZone != "UTC" || p.ServerTime.IsZero() {
			t.Fatalf("%v %s", err, raw)
		}
		return p
	}
	accept := func(r teamResponse) map[string]any {
		t.Helper()
		if r.Status != "succeeded" || r.Data == nil {
			t.Fatalf("missing receipt %+v", r)
		}
		return r.Data
	}
	when := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	once := fmt.Sprintf(`{"at":%q,"message":"本周跟进 100%%"}`, when.Format(time.RFC3339))
	id := int64(accept(user.tool("schedule_once", once, "once"))["schedule_id"].(float64))
	if again := accept(user.tool("schedule_once", once, "once")); again["schedule_id"] != float64(id) {
		t.Fatal("replay created another reminder")
	}
	if r := user.tool("schedule_once", fmt.Sprintf(`{"at":%q,"message":" "}`, when.Format(time.RFC3339)), "empty"); r.Status == "succeeded" {
		t.Fatal(r)
	}
	daily := `{"mode":"message","target":"self","content":"本周跟进 2","daily_at":"11:55","weekdays":"1,2,3,4,5"}`
	dID := int64(accept(user.tool("schedule_recurring_push", daily, "daily"))["schedule_id"].(float64))
	first := list(user, "limit=1")
	next := list(user, "offset=1&limit=1")
	if !first.More || next.More || len(first.Rows) != 1 || len(next.Rows) != 1 || first.Rows[0].ID == next.Rows[0].ID {
		t.Fatalf("paging %+v %+v", first, next)
	}
	exact := fmt.Sprintf("q=%%23%d&status=all", id)
	rows := list(user, exact).Rows
	if len(rows) != 1 || rows[0].ID != id || rows[0].Generation != 1 || !rows[0].DeliveryEnabled || !rows[0].TargetsViewer || !rows[0].FireAt.Equal(when) {
		t.Fatal(rows)
	}
	if len(list(user, "q="+url.QueryEscape("100%")).Rows) != 1 {
		t.Fatal("literal query")
	}
	change := fmt.Sprintf(`{"schedule_id":%d,"expected_generation":1,"at":%q}`, id, when.Add(time.Hour).Format(time.RFC3339))
	edited := accept(user.tool("update_schedule", change, "edit"))
	if edited["occurrence_generation"] != float64(2) {
		t.Fatal(edited)
	}
	if r := user.tool("update_schedule", change, "stale-edit"); r.ErrorType != "schedule_changed" {
		t.Fatalf("accepted stale edit %+v", r)
	}
	cancel := func(gen int) string { return fmt.Sprintf(`{"schedule_id":%d,"expected_generation":%d}`, id, gen) }
	if r := user.tool("cancel_schedule", cancel(1), "stale-cancel"); r.ErrorType != "schedule_changed" {
		t.Fatalf("accepted stale cancel %+v", r)
	}
	accept(user.tool("cancel_schedule", cancel(2), "cancel"))
	if len(list(user, "status=cancelled").Rows) != 1 || len(list(user, "").Rows) != 1 {
		t.Fatal("bad status filter")
	}
	updated := accept(user.tool("update_schedule", fmt.Sprintf(`{"schedule_id":%d,"daily_at":"14:00","expected_generation":1,"weekdays":"2,4"}`, dID), "weekdays"))
	if updated["schedule_id"] != float64(dID) {
		t.Fatal(updated)
	}
	private := accept(admin.tool("schedule_once", once, "admin"))["schedule_id"]
	if len(list(user, "q=%23"+fmt.Sprint(private)).Rows) != 0 {
		t.Fatal("other user's reminder")
	}
	shared, err := db.CreateSchedule(ctx, &store.Schedule{Kind: store.ScheduleOnce, UserID: member.ID, Target: fmt.Sprint(member.ID), Message: "共享日程", CreatedBy: boss.ID, FireAt: when})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"update_schedule", "cancel_schedule"} {
		if r := user.tool(name, fmt.Sprintf(`{"schedule_id":%d}`, shared.ID), "foreign-"+name); r.Status == "succeeded" {
			t.Fatal(name, r)
		}
	}
	for _, enable := range []bool{false, true} {
		input := fmt.Sprintf(`{"scope":"schedule","enabled":%t,"schedule_id":%d}`, enable, shared.ID)
		accept(user.tool("set_schedule_subscription", input, fmt.Sprintf("mute-%t", enable)))
		row := list(user, fmt.Sprintf("q=%%23%d", shared.ID)).Rows[0]
		if row.Status != "active" || row.DeliveryEnabled != enable {
			t.Fatal(row)
		}
	}
	for _, bad := range []string{"status=bogus", "offset=-1", "limit=300", "q=%00"} {
		user.request("GET", "/api/schedules?"+bad, "", "", 400)
	}
}
