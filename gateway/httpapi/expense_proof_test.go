package httpapi

import (
	"fmt"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"strings"
	"testing"
	"time"
)

func TestExpenseReviewScopeAndReconcileAPI(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin, reviewer := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	root := t.TempDir()
	admin.h = (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC, FileRoot: root}, fileStorePath: root}).Handler()
	reviewer.h = admin.h
	original := admin.tool("record_expense", `{"entry":{"date":"2025-04-20","currency":"CNY","total":"40","items":[{"name":"材料","amount":"40"}]}}`, "charge")
	if original.Status != "succeeded" {
		t.Fatal(original)
	}
	id := fmt.Sprint(original.Data["id"])
	proof := admin.uploadFor("proof.txt", "supply", "supply", "receipt", 200)
	other := admin.uploadFor("other.txt", "unrelated", "unrelated", "receipt", 200)
	args := fmt.Sprintf(`{"id":%s,"revision":1,"action":"attach","file_id":%d,"reason":"补原件"}`, id, proof)
	if r := admin.tool("review_expense", args, "supply-proof"); r.Status != "succeeded" {
		t.Fatal(r)
	}
	base := "/api/expenses/" + id
	path := fmt.Sprintf("%s/proofs/%d", base, proof)
	csv := `{"month":"2025-04","scope":"team","statement":"日期,金额,币种\n2025-04-20,40,CNY"}`
	reviewer.request("GET", path, "", "", 404)
	reviewer.request("POST", "/api/expenses/reconcile", csv, "", 403)
	reviewer.request("GET", base+"/history", "", "", 404)
	if err := db.GrantPerm(t.Context(), store.Grant{GrantedBy: boss.ID, UserID: member.ID, Kind: store.KindActive, Action: "review_expenses", Target: store.TargetAll}); err != nil {
		t.Fatal(err)
	}
	if got := reviewer.request("GET", path, "", "", 200); got != "supply" {
		t.Fatal(got)
	}
	reviewer.request("GET", fmt.Sprintf("%s/proofs/%d", base, other), "", "", 404)
	reviewer.request("GET", fmt.Sprintf("/api/files/%d", proof), "", "", 403)
	if got := reviewer.request("GET", base+"/history", "", "", 200); !strings.Contains(got, `"action":"attach"`) {
		t.Fatal(got)
	}
	if got := reviewer.request("POST", "/api/expenses/reconcile", csv, "", 200); !strings.Contains(got, `"matched":1`) {
		t.Fatal(got)
	}
	if err := db.RevokePerm(t.Context(), boss.ID, store.KindActive, member.ID, "review_expenses", store.TargetAll); err != nil {
		t.Fatal(err)
	}
	reviewer.request("GET", path, "", "", 404)
}
