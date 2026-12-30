package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func purchase(day string, packs Quantity, cost Money) Entry {
	return Entry{Status: Posted, Draft: Draft{Date: day, Currency: "CNY", Category: "日用品", Total: cost,
		Items: []Item{{Name: "饮用水", Spec: "500ml×24", Quantity: packs * 1000, Unit: "箱", Amount: cost}}}}
}
func TestExactCostAndQuantity(t *testing.T) {
	var d Draft
	err := json.Unmarshal([]byte(`{"date":"2026-10-31","currency":"cny","total":"0.30","items":[{"name":"甲","amount":0.10,"quantity":"1.025","unit":"kg"},{"name":"乙","amount":"0.20"}]}`), &d)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	if err = d.Normalize(today); err != nil {
		t.Fatal(err)
	}
	if d.Total != 30 || d.Currency != "CNY" || d.Items[0].Quantity != 1025 || d.Total.String() != "0.30" {
		t.Fatal(d)
	}
	out, _ := json.Marshal(d)
	if !strings.Contains(string(out), `"quantity":"1.025"`) {
		t.Fatal(string(out))
	}
	for _, bad := range []string{`"1.001"`, `"-2"`, `"0.9999"`, `"1e9"`, `" "`, `"20."`, `1e6`, `"9999999999999999"`} {
		var v Money
		if json.Unmarshal([]byte(bad), &v) == nil {
			t.Error(bad)
		}
	}
	d.Total++
	if d.Normalize(today) == nil {
		t.Fatal("discrepancy accepted")
	}
	d.Total--
	d.Currency = "JPY"
	if d.Normalize(today) == nil {
		t.Fatal("fraction of a yen accepted")
	}
	d.Currency = "CNY"
	d.Items[0].Unit = ""
	if d.Normalize(today) == nil {
		t.Fatal("missing unit")
	}
	d.Items[0].Unit = "kg"
	d.Date = "2026-11-01"
	if d.Normalize(today) == nil {
		t.Fatal("future accepted")
	}
}
func TestMonthlyChangeAndSplitPurchases(t *testing.T) {
	prior := []Entry{purchase("2026-11-30", 2, 4000), purchase("2026-12-31", 2, 4000)}
	current := purchase("2027-01-31", 4, 8000)
	checks := Assess(current.Draft, prior)
	if len(checks) != 1 || checks[0].Kind != "quantity" || !strings.Contains(checks[0].Question, "4 箱") || !strings.Contains(checks[0].Question, "2027 年 1 月") {
		t.Fatal(checks)
	}
	for _, missing := range [][]Entry{nil, prior[:1], prior[1:]} {
		if c := Assess(current.Draft, missing); len(c) > 0 {
			t.Fatal(c)
		}
	}
	left := purchase("2027-01-08", 2, 4000)
	right := purchase("2027-01-31", 2, 4000)
	if c := Assess(right.Draft, append(prior, left)); len(c) != 1 || c[0].Kind != "quantity" {
		t.Fatal(c)
	}
	for _, field := range []string{"spec", "currency", "unit", "name", "void", "pending"} {
		a := purchase("2026-12-31", 2, 4000)
		switch field {
		case "spec":
			a.Items[0].Spec = "350ml×24"
		case "currency":
			a.Currency = "HKD"
		case "unit":
			a.Items[0].Unit = "包"
		case "name":
			a.Items[0].Name = "牛奶"
		case "void":
			a.Status = Voided
		case "pending":
			a.Status = Pending
		}
		if got := Assess(current.Draft, []Entry{prior[0], a}); len(got) != 0 {
			t.Fatalf("%s mixed %v", field, got)
		}
	}
}
func TestPriceAndReceiptKeys(t *testing.T) {
	if !priceIncreased(15, 1000, 10, 1000) || priceIncreased(14, 1000, 10, 1000) || !priceIncreased(75_000_000_000, 1_000_000_000, 500_000_000_000_000, 10_000_000_000_000) {
		t.Fatal("price boundary rounded or overflowed")
	}
	before := purchase("2026-04-03", 1, 300)
	after := purchase("2026-04-05", 1, 3000)
	before.Items[0].Name = "可乐"
	after.Items[0].Name = " 可 乐 "
	before.Items[0].Unit = "瓶"
	after.Items[0].Unit = "瓶"
	c := Assess(after.Draft, []Entry{before})
	if len(c) != 1 || c[0].Kind != "price" || !strings.Contains(c[0].Question, "3.00 CNY/瓶") {
		t.Fatal(c)
	}
	after.Items[0].Quantity = 10000
	if c := Assess(after.Draft, []Entry{before}); len(c) != 0 {
		t.Fatal(c)
	}
	after.Date = before.Date
	after.Total = before.Total
	if c := Assess(after.Draft, []Entry{before}); len(c) != 1 || c[0].Kind != "similar" {
		t.Fatal(c)
	}
	a := Draft{InvoiceNo: "１２３４ ５６７８", InvoiceCode: "ABCD"}
	b := Draft{InvoiceNo: "12345678", InvoiceCode: "abcd"}
	if a.InvoiceKey() != b.InvoiceKey() {
		t.Fatal("normalized serial")
	}
	b.InvoiceCode = "XX"
	if a.InvoiceKey() == b.InvoiceKey() {
		t.Fatal("short serial collision")
	}
	a.InvoiceCode = ""
	if a.InvoiceKey() != "" {
		t.Fatal("short serial without an issuer is not unique")
	}
	d := before.Draft
	d.InvoiceNo = a.InvoiceNo
	if got := Assess(d, nil); len(got) != 1 || got[0].Kind != "invoice" {
		t.Fatal(got)
	}
	d.Merchant = "商店"
	if d.InvoiceKey() == "" || len(Assess(d, nil)) != 0 {
		t.Fatal("missing issuer key")
	}
}

func TestPrintedAndTypedPackSizes(t *testing.T) {
	base := []Entry{purchase("2026-10-02", 2, 4000), purchase("2026-11-01", 2, 4000)}
	base[0].Items[0].Spec = "５００ ml＊２４"
	base[1].Items[0].Spec = "500MLx24"
	now := purchase("2026-12-01", 4, 8000)
	if c := Assess(now.Draft, base); len(c) != 1 || c[0].Kind != "quantity" {
		t.Fatal(c)
	}
	now.Items[0].Spec = "500ml×12"
	if c := Assess(now.Draft, base); len(c) != 0 {
		t.Fatal(c)
	}
}
func TestReportingDoesNotMixMoneyOrStatus(t *testing.T) {
	items := []Entry{purchase("2026-11-30", 2, 4000), purchase("2026-12-31", 2, 4000), purchase("2027-01-02", 4, 8000),
		purchase("2027-01-15", 2, 4000), purchase("2027-01-16", 1, 1200), purchase("2027-01-17", 1, 9000)}
	items[3].Status = Pending
	items[4].Status = Voided
	items[5].Currency = "JPY"
	r := Summarize(time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC), true, items)
	if r.Posted != 2 || r.Pending != 1 || r.Voided != 1 || len(r.Entries) != 4 || len(r.Trends) != 1 || r.Trends[0].Quantities[2] != 4000 ||
		len(r.Totals) != 2 || r.Totals[0].Currency != "CNY" || r.Totals[0].Posted != 8000 || r.Totals[0].Pending != 4000 || r.Totals[0].Categories["日用品"] != 8000 || r.Totals[1].Posted != 9000 {
		t.Fatalf("%+v", r)
	}
}
