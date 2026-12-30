package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/documentindex"
	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
)

const expenseFixture = `{"decision":"record","paid":true,"entry":{"date":"2025-06-12","currency":"CNY","total":"30","items":[{"name":"可乐","quantity":"1","unit":"瓶","amount":"30"}]}}`

func TestRecognizeExpenseRequiresGrounding(t *testing.T) {
	ctx := t.Context()
	today := time.Date(2025, 6, 12, 23, 0, 0, 0, time.UTC)
	who := &store.User{ID: 9}
	change := func(a, b string) string { return strings.Replace(expenseFixture, a, b, 1) }
	for _, tc := range []struct {
		raw, text, check string
		reject           bool
	}{
		{expenseFixture, "消费３０元", "", false},
		{expenseFixture, "三十元", "payment", false},
		{expenseFixture, "130.01 元", "payment", false},
		{expenseFixture, "2025-05-30 12:30 买了一瓶可乐", "payment", false},
		{expenseFixture, "上月30日买了一瓶可乐", "payment", false},
		{change("CNY", "JPY"), "实付30日元", "", false},
		{expenseFixture, "花了30,50", "payment", false},
		{change(`"quantity":"1"`, `"quantity":"30"`), "开会买了30瓶", "payment", false},
		{change(`"quantity":"1"`, `"quantity":"30"`), "30日开会买了30瓶，支付30元", "", false},
		{change("true", "false"), "30 元", "payment", false},
		{change(`"record"`, `"review","question":"这一瓶价格较高，是特殊场所消费吗？"`), "30元", "context", false},
		{change(`"amount":"30"`, `"amount":"20"`), "30元", "", true},
		{change(`"total":"30"`, `"total":null`), "30元", "", true},
		{change("2025-06-12", "2025-06-13"), "30元", "", true},
		{change("record", "unrelated"), "可乐广告", "", true},
		{`{"decision":"clarify","question":"实际买了几瓶？"}`, "这个多少钱？", "", true},
		{`{"decision":"auto"}`, "30", "", true},
		{"broken JSON", "30", "", true},
	} {
		d := Deps{SubcallAI: func(_ context.Context, u *store.User, r SubcallRequest) (string, error) {
			if who != u || !r.JSONOutput || r.Purpose != "expense" || !strings.Contains(r.Prompt, tc.text) || !strings.Contains(r.Prompt, "2025-06-12") {
				t.Fatal("wrong model boundary")
			}
			return tc.raw, nil
		}}
		entry, checks, err := recognizeExpense(ctx, d, who, tc.text, nil, today)
		if (err != nil) != tc.reject || (!tc.reject && entry.Total != 3000) {
			t.Fatalf("%+v => %v %v", tc, entry, err)
		}
		if tc.check != "" && (len(checks) != 1 || checks[0].Kind != tc.check) || tc.check == "" && len(checks) > 0 {
			t.Fatalf("%+v => %v", tc, checks)
		}
	}
	if !mentionsAmount("CNY 12,345.67", ledger.Draft{Total: 1234567}) {
		t.Fatal("localized amount")
	}
	d := Deps{SubcallAI: func(context.Context, *store.User, SubcallRequest) (string, error) {
		return "", errors.New("private response")
	}}
	if _, _, err := recognizeExpense(ctx, d, who, "x", nil, today); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestRecoverInterruptedExpenseFromOriginalRevision(t *testing.T) {
	db := openToolsTestStore(t)
	u := mkToolsUser(t, db, "owner", false)
	other := mkToolsUser(t, db, "other", false)
	ctx := WithResultData(ai.WithToolInvocationKey(t.Context(), "test-lost-response"))
	const name = "record_expense"
	key := toolInvocationRequestKey(ctx, u.ID, name)
	args := json.RawMessage(`{"text":"实付30元"}`)
	if _, created, err := db.BeginExternalAction(ctx, key, "tool:"+name, canonicalArgsHash(args)); err != nil || !created {
		t.Fatal(created, err)
	}
	var fixture recognizedExpense
	if err := json.Unmarshal([]byte(expenseFixture), &fixture); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	entry, err := db.RecordExpense(ctx, u.ID, store.ExpenseInput{Draft: fixture.Entry, RequestKey: key, Source: "text"}, now)
	if err != nil {
		t.Fatal(err)
	}
	// The commit was visible, but the process stopped before settling the
	// receipt. A newer, separate review must not rewrite that first response.
	if _, err := db.ReviewExpense(ctx, u.ID, store.ExpenseReview{ID: entry.ID, Revision: 1, Action: "void", Reason: "录入错误"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExpenseRegistration(ctx, other.ID, key, now.Add(-time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := db.ExpenseRegistration(ctx, u.ID, key, now.Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	want, err := expenseResult(ctx, entry)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range ForUser(Deps{Store: db}, u, nil) {
		if tool.Name != name {
			continue
		}
		for range 2 {
			got, err := tool.Handler(ctx, args)
			if err != nil || got != want {
				t.Fatalf("recovered %s, want %s: %v", got, want, err)
			}
		}
		r, err := db.ExpenseReport(ctx, u.ID, false, time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC))
		if err != nil || r.Voided != 1 || len(r.Entries) != 1 {
			t.Fatal(r, err)
		}
		return
	}
	t.Fatal("missing expense tool")
}

func TestPrivateExpenseTools(t *testing.T) {
	db := openToolsTestStore(t)
	u := mkToolsUser(t, db, "employee", false)
	d := Deps{Store: db, FileRoot: t.TempDir(), SubcallAI: func(context.Context, *store.User, SubcallRequest) (string, error) {
		return strings.Replace(expenseFixture, `"record"`, `"review","question":"请核实单瓶价格"`, 1), nil
	}}
	if len(expenseTools(d, &store.User{IsWorker: true})) != 0 {
		t.Fatal("Worker has access")
	}
	ts := expenseTools(d, u)
	for _, tool := range ts {
		if !tool.AuditMetadataOnly || !tool.GroupSensitive || tool.Domain != CapabilityFinance {
			t.Fatal(tool.Name)
		}
		result, err := tool.Handler(WithInteractionChannel(t.Context(), "telegram:group:77"), json.RawMessage("{}"))
		if err != nil || !ToolResultRejected(result) {
			t.Fatal(result, err)
		}
	}
	if len(StripGroupSensitive(ts)) != 0 {
		t.Fatal("visible group tools")
	}
	ts = ForUser(d, u, nil)
	res := callToolByName(t, ts, "record_expense", map[string]string{"text": "今天可乐 1 瓶 30 元"})
	if !strings.Contains(res, "待核对") || !strings.Contains(res, "核实单瓶价格") {
		t.Fatal(res)
	}
	res = callToolByName(t, ts, "expense_report", map[string]string{"month": "2025-06", "status": "pending", "query": "可乐"})
	if !strings.Contains(res, "待核对 30.00") || !strings.Contains(res, "明细符合 1 笔") {
		t.Fatal(res)
	}
	res = callToolByName(t, ts, "expense_report", map[string]string{"month": "2025-06", "scope": "team"})
	if !ToolResultRejected(res) {
		t.Fatal("unauthorized", res)
	}
	res = callToolByName(t, ts, "export_expenses", map[string]string{"month": "2025-06"})
	if !strings.Contains(res, ".xlsx") {
		t.Fatal(res)
	}
	files, _, err := db.FileLibraryPage(t.Context(), u.ID, time.Time{}, "", 0, 5)
	if err != nil || len(files) != 1 || files[0].Source != store.FileSourceExpenseReport {
		t.Fatal(files, err)
	}
	jobs, err := db.ClaimFilesForContentIndex(t.Context(), 10, "test")
	if err != nil || len(jobs) > 0 {
		t.Fatal("spreadsheet indexed", err)
	}
}

func TestExpenseRecognizesOneReceiptAndWithholdsConflictingOCR(t *testing.T) {
	const main = "编号 0012 水 24 Hh 实付 CNY 40.00"
	for _, tc := range []struct {
		alt               string
		include, conflict bool
	}{
		{"编号 0012 水 24 瓶 实付 CNY 40.00", true, false},
		{"编号0012水24Hh实付CNY 40.00", false, false},
		{"编号 0012 水 24 瓶 实付 CNY 4000", false, true},
		{"编号 0012 水 24 瓶 实付 CNY -40.00", false, true},
		{"编号 12 水 24 瓶 实付 CNY 40.00", false, true},
		{"编号 0012 水 2 4 瓶 实付 CNY 40.00", false, true},
		{"编号 0012 水 12 瓶 实付 CNY 40.00", false, true},
		{"", false, false},
	} {
		input, conflict := expenseRecognitionInput("会议", documentindex.ReceiptReading{Text: main, Scanned: true, Alternate: tc.alt}, nil)
		var data map[string]any
		if err := json.Unmarshal(input, &data); err != nil {
			t.Fatal(err)
		}
		v, ok := data["same_receipt_ocr"]
		if data["receipt"] != main || ok != tc.include || ok && v != tc.alt || conflict != tc.conflict {
			t.Errorf("%q yielded %s conflict=%v", tc.alt, input, conflict)
		}
	}
}
