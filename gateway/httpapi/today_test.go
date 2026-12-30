package httpapi

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
)

// The web form helper commits only on a typed successful result. A plain
// sentence after a write would otherwise leave a stale row or invite a retry.
func TestWebDayAndDraftActionReceipts(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	web, admin := newTeamClient(t, db, member), newTeamClient(t, db, boss)
	_, err := db.Pool().Exec(ctx, `INSERT INTO material_cases(owner_id,source,source_ref,title,status)
        VALUES($1,'file','1','会议材料','needs_input')`, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	get := func(later bool) store.DailyWork {
		t.Helper()
		path := "/api/today"
		if later {
			path += "?later=1"
		}
		var day store.DailyWork
		if err := json.Unmarshal([]byte(web.request("GET", path, "", "", 200)), &day); err != nil {
			t.Fatal(err)
		}
		return day
	}
	check := func(c teamClient, name, body, key string) {
		t.Helper()
		got := c.tool(name, body, key)
		if got.Status != "succeeded" || got.Data["id"] == nil || !reflect.DeepEqual(got, c.tool(name, body, key)) {
			t.Fatalf("%s missing typed or repeatable result: %+v", name, got)
		}
	}
	today := get(false)
	if len(today.Items) != 1 {
		t.Fatal(today)
	}
	m := today.Items[0]
	fields := fmt.Sprintf(`"id":%d,"revision":%d`, m.ID, m.Revision)
	check(web, "defer_day_item", fmt.Sprintf(`{%s,"kind":"material","action":"later","until":%q}`, fields, time.Now().UTC().Add(time.Hour).Format(time.RFC3339)), "delay-material")
	if v := get(true); v.Total != 0 || v.Later != 1 {
		t.Fatal(v)
	}
	check(web, "defer_day_item", `{`+fields+`,"kind":"material","action":"restore"}`, "restore-material")
	if v := get(false); v.Total != 1 || v.Later != 0 {
		t.Fatal(v)
	}
	check(web, "complete_material", `{`+fields+`}`, "complete-material")
	if v := get(false); v.Total != 0 || v.Later != 0 {
		t.Fatal(v)
	}
	if v := web.tool("complete_material", `{`+fields+`}`, "expired-material"); v.Status != "rejected" {
		t.Fatal(v)
	}
	check(admin, "propose_expense_policy", `{"body":"请提供会议人数。","category":"活动"}`, "propose-policy")
	check(admin, "create_eval_case", `{"name":"模拟输入","user_input":"查看今日待办","assertions":{"required_tools":["my_day"]}}`, "draft-eval")
	if v := admin.tool("create_eval_case", `{"name":"secret@example.test","user_input":"测试"}`, "private-eval"); v.Status != "rejected" {
		t.Fatal(v)
	}
}
