package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/ledger"
)

func TestExpensePoliciesWebApproval(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	a, m := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	body := a.request("POST", "/api/tools/propose_expense_policy", `{"body":"活动费用附用途","category":"活动","require_note":true}`, "policy-1", 200)
	if !strings.Contains(body, "已送审") {
		t.Fatal(body)
	}
	body = a.request("GET", "/api/expenses?scope=team", "", "", 200)
	var r ledger.Report
	if err := json.Unmarshal([]byte(body), &r); err != nil || len(r.Policies) != 1 || r.Policies[0].Status != "draft" {
		t.Fatal(body, err)
	}
	if body := m.request("GET", "/api/expenses", "", "", 200); strings.Contains(body, "活动费用附用途") {
		t.Fatal(body)
	}
	path := fmt.Sprint("/api/expenses/policies/", r.Policies[0].ID)
	pub := `{"action":"publish"}`
	m.request("POST", path, pub, "", 403)
	a.request("POST", path, pub, "", 200)
	a.request("POST", path, pub, "", 409)
	if body := m.request("GET", "/api/expenses", "", "", 200); !strings.Contains(body, "活动费用附用途") || strings.Contains(body, "boss") {
		t.Fatal(body)
	}
	a.request("POST", path, `{"action":"retire"}`, "", 200)
}
