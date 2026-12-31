package httpapi

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zdypro888/nbco/tools"
)

func TestTodayCustomSourceTransportAndReplay(t *testing.T) {
	db, boss, user := openAdminAPIFixture(t)
	admin, web := newTeamClient(t, db, boss), newTeamClient(t, db, user)
	body := `{"action":"create","source":"项目待复查","external_key":"ABC_1","title":"评估反馈","note":"个人备注"}`
	result := web.tool("save_day_item", body, "new-entry")
	if result.Status != "succeeded" || result.Data["kind"] != "custom" || result.Data["revision"] != float64(1) {
		t.Fatal(result)
	}
	for _, key := range []string{"new-entry", "new-delivery"} {
		if out := web.tool("save_day_item", body, key); out.Status != "succeeded" || out.Data["id"] != result.Data["id"] {
			t.Fatal(out)
		}
	}
	id := fmt.Sprint(result.Data["id"])
	path := "/api/today?item=" + id
	info := web.request("GET", path, "", "", 200)
	if !strings.Contains(info, "个人备注") {
		t.Fatal(info)
	}
	admin.request("GET", path, "", "", 404)
	if out := admin.tool("get_day_item", `{"id":`+id+"}", ""); out.Status != "rejected" {
		t.Fatal(out)
	}
	if out := web.tool("get_day_item", `{"source":"项目待复查","external_key":"ABC_1"}`, ""); out.Status != "succeeded" || !strings.Contains(out.Result, "个人备注") {
		t.Fatal(out)
	}
	if out := web.tool("my_day", `{"source":"项目待复查"}`, ""); !strings.Contains(out.Result, `"total":1`) || strings.Contains(out.Result, "ABC_1") || strings.Contains(out.Result, "个人备注") {
		t.Fatal(out)
	}
	if got := web.request("GET", "/api/today?source=other", "", "", 200); !strings.Contains(got, `"total":0`) {
		t.Fatal(got)
	}
	done := `{"id":` + id + `,"revision":1,"action":"complete"}`
	if out := web.tool("save_day_item", done, "finish"); out.Status != "succeeded" || out.Data["closed"] != true || out.Data["revision"] != float64(2) {
		t.Fatal(out)
	}
	if out := web.tool("save_day_item", body, "reconnect"); out.Status != "rejected" {
		t.Fatal(out)
	}
	if got := web.request("GET", "/api/today", "", "", 200); !strings.Contains(got, `"total":0`) {
		t.Fatal(got)
	}
}

func TestTodayAndExpenseDirectUserCatalog(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	manager, err := newIHTMLTicketManager()
	if err != nil {
		t.Fatal(err)
	}
	ticket, _, err := manager.issue(boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.IssueAPIToken(ctx, boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{store: db, deps: tools.Deps{Store: db}, ihtmlTickets: manager}
	handler := s.Handler()
	names := []string{"inspect_followups", "my_day", "save_day_item", "get_day_item", "defer_day_item", "complete_material", "task_waits", "preview_expense_policy", "suggest_expense_question", "record_expense"}
	for _, name := range names {
		r := httptest.NewRequest("POST", "/api/tools/"+name, strings.NewReader("{}"))
		r.Header.Set("X-Ihtml-User", ticket)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("delegated %s got %d", name, w.Code)
		}
	}
	for _, delegated := range []bool{true, false} {
		r := httptest.NewRequest("POST", "/mcp", nil)
		if delegated {
			r.Header.Set("X-Ihtml-User", ticket)
		} else {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		client, server := mcp.NewInMemoryTransports()
		svc := s.mcpServer(r)
		if svc == nil {
			t.Fatal("auth failed")
		}
		session, err := svc.Connect(ctx, server, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		have := map[string]bool{}
		for tool, err := range c.Tools(ctx, nil) {
			if err != nil {
				t.Fatal(err)
			}
			have[tool.Name] = true
		}
		if len(have) == 0 {
			t.Fatal("empty catalog")
		}
		for _, name := range names {
			if have[name] == delegated {
				t.Errorf("delegated=%v: unexpected exposure of %s", delegated, name)
			}
		}
	}
}
