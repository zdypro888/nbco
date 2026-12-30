package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestConcurrentExpenseRequestDoesNotSettleUnknownResult(t *testing.T) {
	db, _, member := openAdminAPIFixture(t)
	u := newTeamClient(t, db, member)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	model := func(ctx context.Context, _ *store.User, _ tools.SubcallRequest) (string, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return `{"decision":"record","paid":true,"entry":{"date":"2025-04-10","currency":"CNY","total":"30","items":[{"name":"资料夹","amount":"30"}]}}`, nil
	}
	u.h = (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC, SubcallAI: model}}).Handler()
	const path, text, key = "/api/tools/record_expense", `{"text":"付了30元买资料夹"}`, "same-expense"
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(text))
		r.Header.Set("Authorization", "Bearer "+u.token)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		u.h.ServeHTTP(w, r)
		return w
	}
	results := make(chan *httptest.ResponseRecorder, 1)
	go func() { results <- send() }()
	select {
	case <-entered:
	case early := <-results:
		t.Fatalf("request finished before recognition: %d %s", early.Code, early.Body)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("recognition did not start")
	}
	duplicate := send()
	close(release)
	first := <-results
	retry := send()
	if duplicate.Code != http.StatusConflict || first.Code != http.StatusOK || retry.Code != http.StatusOK ||
		!strings.Contains(first.Body.String(), `"status":"posted"`) || strings.TrimSpace(first.Body.String()) != strings.TrimSpace(retry.Body.String()) || calls.Load() != 1 {
		t.Fatalf("duplicate=%d first=%d %s retry=%d %s calls=%d", duplicate.Code, first.Code, first.Body, retry.Code, retry.Body, calls.Load())
	}
	u.request("POST", path, `{"text":"另付40元"}`, key, http.StatusConflict)
	report, err := db.ExpenseReport(t.Context(), member.ID, false, time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(report.Entries) != 1 || report.Posted != 1 || report.Totals[0].Posted != 3000 {
		t.Fatal(report, err)
	}
}

func TestExpenseFromWebToWorkbook(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	root := t.TempDir()
	calls := 0
	model := func(ctx context.Context, u *store.User, r tools.SubcallRequest) (string, error) {
		calls++
		if u.ID != member.ID || !strings.Contains(r.Prompt, "凭据合成文本") {
			t.Fatal("receipt sent by wrong actor or with no evidence")
		}
		return `{"decision":"record","paid":true,"entry":{"date":"2025-04-10","currency":"CNY","total":"36.50","merchant":"星光商店","invoice_no":"00012345678901234567","category":"日用品","items":[{"name":"矿泉水","quantity":"2","unit":"箱","amount":"36.50"}]}}`, nil
	}
	user.h = (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC, FileRoot: root, SubcallAI: model}, fileStorePath: root}).Handler()
	admin.h = user.h
	id := user.uploadFor("小票.txt", "凭据合成文本 实付 36.50 元", "intake", "receipt", 200)
	body := fmt.Sprintf(`{"file_id":%d}`, id)
	if r := admin.tool("record_expense", body, "not-mine"); r.Status != "rejected" || calls != 0 {
		t.Fatal(r, calls)
	}
	user.request("POST", "/api/tools/record_expense", body, "", 428)
	first := user.tool("record_expense", body, "new")
	if first.Status != "succeeded" || first.Data["status"] != ledger.Pending {
		t.Fatalf("%+v", first)
	}
	if again := user.tool("record_expense", body, "new"); calls != 1 || again.Data["id"] != first.Data["id"] {
		t.Fatal(again, calls)
	}
	if dupe := user.tool("record_expense", body, "new-again"); calls != 1 || dupe.ErrorType != "duplicate_expense" {
		t.Fatal(dupe, calls)
	}
	q := "/api/expenses?month=2025-04"
	user.request("GET", q+"&scope=team", "", "", 403)
	user.request("GET", q+"&format=xlsx&scope=team", "", "", 403)
	user.request("GET", q+"&format=csv", "", "", 400)
	user.request("GET", "/api/expenses?month=2025-13", "", "", 400)
	read := func(c teamClient, scope string) ledger.Report {
		t.Helper()
		var r ledger.Report
		if err := json.Unmarshal([]byte(c.request("GET", q+scope, "", "", 200)), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	p := read(user, "")
	if p.Pending != 1 || p.Posted != 0 || p.Entries[0].FileID != id || p.Totals[0].Posted != 0 || p.Entries[0].Checks[0].Kind != "receipt" {
		t.Fatal(p)
	}
	if len(read(admin, "").Entries) != 0 {
		t.Fatal("private view included another employee")
	}
	approve := fmt.Sprintf(`{"id":%d,"action":"confirm","revision":1,"reason":"同事培训，核实已付"}`, p.Entries[0].ID)
	if a := user.tool("review_expense", approve, "approve"); a.Data["status"] != ledger.Posted {
		t.Fatal(a)
	}
	if a := user.tool("review_expense", approve, "stale"); a.Status != "rejected" {
		t.Fatal(a)
	}
	manual := `{"entry":{"date":"2025-04-21","currency":"CNY","total":"14.50","category":"办公耗材","items":[{"name":"打印纸","quantity":"1","unit":"包","amount":"14.50"}]}}`
	if a := user.tool("record_expense", manual, "manual"); a.Data["status"] != ledger.Posted || calls != 1 {
		t.Fatal(a, calls)
	}
	total := read(admin, "&scope=team")
	if total.Posted != 2 || total.Pending != 0 || total.Totals[0].Posted != 5100 {
		t.Fatal(total)
	}
	if !strings.HasPrefix(admin.request("GET", q+"&scope=team&format=xlsx", "", "", 200), "PK") {
		t.Fatal("not a workbook")
	}
}
