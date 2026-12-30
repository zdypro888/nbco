package ledger

import (
	"strings"
	"testing"
	"time"
)

func TestReconcileOnlyUniqueSignedPostedPairs(t *testing.T) {
	m := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	a := purchase("2026-12-20", 1, 330)
	a.ID = 1
	a.Merchant = "便利店"
	b := purchase("2026-12-20", 1, 330)
	b.ID = 2
	b.Merchant = "超市"
	c := purchase("2026-12-20", 1, 330)
	c.ID = 3
	c.RefundOf = 1
	d := purchase("2026-12-20", 1, 250)
	d.ID = 4
	d.Status = Pending
	r := Summarize(m, false, []Entry{a, b, c, d})
	head := "日期,金额,币种,商家,方向\n"
	one := "2026-12-20,3.30,CNY,便利店,支出\n"
	x, err := r.Reconcile("\ufeff" + head + one + "2026/12/20,3.30,cny,,退款\n2026-12-20,2.50,CNY,,支出")
	if err != nil || x.Matched != 2 || len(x.Unmatched) != 1 || x.Unmatched[0] != 2 || x.Rows[2].Status != "missing" || x.Rows[1].Candidates[0] != 3 {
		t.Fatal(x, err)
	}
	x, err = r.Reconcile(head + one + one)
	if err != nil || x.Matched != 0 || x.Uncertain != 2 {
		t.Fatal(x, err)
	}
	x, err = r.Reconcile("date\tamount\tcurrency\n2026-12-20\t3.30\tCNY")
	if err != nil || x.Matched != 0 || x.Uncertain != 1 || len(x.Rows[0].Candidates) != 2 {
		t.Fatal(x, err)
	}
	for _, bad := range []string{head, head + strings.Replace(one, "3.30", "-3.30", 1), head + strings.Replace(one, "3.30", "3.333", 1), head + strings.Replace(one, "12-", "11-", 1), head + strings.Replace(one, "支出", "收入", 1), head + strings.Repeat(one, 2001)} {
		if _, err := r.Reconcile(bad); err == nil {
			t.Fatal("invalid line accepted")
		}
	}
	if Money(-3).String() != "-0.03" {
		t.Fatal("sign lost")
	}
}

func TestExpenseReportPriorHintsScopedAndPrice(t *testing.T) {
	m, _ := time.Parse("2006-01", "2026-12")
	a := purchase("2026-11-10", 1, 300)
	a.ID = 10
	a.OwnerID = 1
	a.Explanation = "会议现场"
	a.Checks = []Check{{"price", "价格?"}}
	b := purchase("2026-12-20", 1, 3000)
	b.OwnerID = 2
	c := b
	c.Status = Pending
	d := c
	d.OwnerID = 1
	r := Summarize(m, true, []Entry{a, b, c, d})
	if len(r.PriceAlerts) != 1 || r.Entries[1].PriorExplanation != "" || !strings.Contains(r.Entries[2].PriorExplanation, "会议现场") {
		t.Fatal(r)
	}
}
