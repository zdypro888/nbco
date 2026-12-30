package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestAdminTaskWaitsAndPrivateDay(t *testing.T) {
	db, lead, member := openAdminAPIFixture(t)
	a, m := newTeamClient(t, db, lead), newTeamClient(t, db, member)
	const endpoint = "/api/admin/task-waits"
	m.request("GET", endpoint, "", "", 403)
	a.request("GET", endpoint+"?days=0", "", "", 400)
	a.request("GET", endpoint+"?offset=-2", "", "", 400)
	if body := a.request("GET", endpoint+"?days=30", "", "", 200); !strings.Contains(body, `"days":30`) {
		t.Fatal(body)
	}
	ids := seedFollowups(t, db, lead)
	var p store.TelegramFollowupPage
	body := a.request("GET", fmt.Sprint("/api/task-followups?limit=1&focus=", ids[2]), "", "", 200)
	if err := json.Unmarshal([]byte(body), &p); err != nil || len(p.Items) != 1 || p.Items[0].ID != ids[2] || p.Pending != 3 {
		t.Fatal(body, err)
	}
	body = a.request("GET", "/api/today", "", "", 200)
	if strings.Contains(body, "群聊原文") || !strings.Contains(body, "演示环境仍未恢复") {
		t.Fatal(body)
	}
	if body = m.request("GET", "/api/today", "", "", 200); strings.Contains(body, "演示环境仍未恢复") {
		t.Fatal(body)
	}
	m.request("GET", "/api/today?offset=-1", "", "", 400)
	m.request("GET", "/api/today?material=0", "", "", 400)
}
