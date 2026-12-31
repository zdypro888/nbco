package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
)

func TestExpenseAdviceIsScopedCurrentAndReadOnly(t *testing.T) {
	db, ctx := openToolsTestStore(t), t.Context()
	owner, peer, admin := mkToolsUser(t, db, "staff-secret", false), mkToolsUser(t, db, "peer", false), mkToolsUser(t, db, "boss-secret", true)
	now := time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)
	add := func(date string, price ledger.Money, no string) ledger.Entry {
		e, err := db.RecordExpense(ctx, owner.ID, store.ExpenseInput{Source: "text", Draft: ledger.Draft{Date: date, Merchant: "merchant-secret", Category: "茶歇", InvoiceNo: no, Currency: "CNY", Total: price, Items: []ledger.Item{{Name: "果汁", Unit: "杯", Quantity: 1000, Amount: price}}}}, now)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	add("2025-05-01", 1000, "12345678901234567890")
	e := add("2025-06-01", 1800, "99887766554433221100")
	if e.Status != ledger.Pending {
		t.Fatal(e)
	}
	input := json.RawMessage(fmt.Sprintf(`{"id":%d,"revision":%d}`, e.ID, e.Revision))
	const request = `{"month":"2025-06","suggest":true,"category":"茶歇"}`
	const advice = `{"settings":{"price_rise_pct":75,"quantity_rise_pct":50,"history_months":2,"match_days":7},"reason":"相近记录少，先用新的涨幅试算。"}`
	const question = `{"question":"这杯果汁的规格和上次一样吗？"}`
	calls := 0
	reply := question
	var during func()
	d := Deps{Store: db, SubcallAI: func(c context.Context, u *store.User, r SubcallRequest) (string, error) {
		calls++
		if u.Name != "" || u.ID < 1 || !r.JSONOutput || r.Reasoning != ai.ReasoningDisabled || strings.Contains(r.Prompt, "secret") || strings.Contains(r.Prompt, "99887766") {
			t.Fatal(u, r)
		}
		if r.Purpose == "expense_policy" && (strings.Contains(r.Prompt, "果汁") || strings.Contains(r.Prompt, "茶歇") || !strings.Contains(r.Prompt, `"comparable":1`)) {
			t.Fatal(r.Prompt)
		}
		if r.Purpose == "expense_question" && (!strings.Contains(r.Prompt, "果汁") || !strings.Contains(r.Prompt, "均价")) {
			t.Fatal(r.Prompt)
		}
		if during != nil {
			during()
		}
		return reply, nil
	}}
	ask := func(user *store.User, raw json.RawMessage, ok bool) {
		t.Helper()
		out, err := suggestExpenseQuestion(WithResultData(ctx), d, user, raw)
		if err != nil || ok == ToolResultRejected(out) || ok && !strings.Contains(out, "这杯果汁") {
			t.Fatal(out, err)
		}
	}
	preview := func(user *store.User, body string, ok bool) {
		t.Helper()
		out, err := previewExpensePolicy(WithResultData(ctx), d, user, []byte(body))
		if err != nil || ok == ToolResultRejected(out) || ok && (!strings.Contains(out, `"price_rise_pct":75`) || !strings.Contains(out, `"trial":`)) {
			t.Fatal(out, err)
		}
	}
	ask(peer, input, false)
	ask(admin, input, false)
	preview(owner, request, false)
	preview(admin, `{"month":"2025-05","suggest":true}`, false)
	if calls != 0 {
		t.Fatal(calls)
	}
	ask(owner, input, true)
	ask(admin, []byte(fmt.Sprintf(`{"id":%d,"revision":1,"scope":"team"}`, e.ID)), true)
	for _, reply = range []string{`{"question":"价格是 300 元吗？"}`, `{"question":"已入账。"}`, `{"question":"请核对？","action":"confirm"}`, `{"question":"<img>？"}`} {
		ask(owner, input, false)
	}
	reply = advice
	preview(admin, request, true)
	for _, reply = range []string{strings.Replace(advice, "75", "9999", 1), strings.Replace(advice, `"reason"`, `"publish":true,"reason"`, 1), "invalid"} {
		preview(admin, request, false)
	}
	r, err := db.ExpenseReport(ctx, admin.ID, true, now)
	if err != nil || len(r.Policies) != 0 || len(r.Entries) != 1 || r.Entries[0].Revision != 1 || r.Entries[0].Status != ledger.Pending {
		t.Fatal(r, err)
	}
	reply = question
	during = func() {
		if _, err := db.ReviewExpense(ctx, owner.ID, store.ExpenseReview{ID: e.ID, Revision: 1, Action: "void", Reason: "录错"}, now); err != nil {
			t.Fatal(err)
		}
	}
	ask(owner, input, false)
}
