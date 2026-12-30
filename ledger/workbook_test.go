package ledger

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestExpenseWorkbook(t *testing.T) {
	month, _ := time.Parse("2006-01", "2026-12")
	e := purchase("2026-12-02", 2, 4040)
	e.ID = 55
	e.InvoiceNo = "00123456789012345678"
	e.Items = append(e.Items, Item{Name: "=1+1 <A&B>", Amount: 10})
	e.Total += 10
	e.Category = "办公*用品?"
	hold := purchase("2026-12-03", 2, 3333)
	hold.Status = Pending
	deleted := purchase("2026-12-04", 2, 9999)
	deleted.Status = Voided
	r := Summarize(month, true, []Entry{e, hold, deleted})
	data, err := r.Workbook(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{}
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || xml.Unmarshal(raw, new(struct{})) != nil {
			t.Fatalf("invalid xml %s", f.Name)
		}
		contents[f.Name] = string(raw)
	}
	s1, s2, s3 := contents["xl/worksheets/sheet1.xml"], contents["xl/worksheets/sheet2.xml"], contents["xl/worksheets/sheet3.xml"]
	for _, s := range []string{"2026-12  全公司费用", "SUMIFS(", "COUNTIFS(", "SUBSTITUTE", "$G$6:$G$8", "<x:v>40.50</x:v>", "<x:v>33.33</x:v>"} {
		if !strings.Contains(s1, s) {
			t.Errorf("missing %s", s)
		}
	}
	if strings.Contains(s1, "99.99") || strings.Contains(s1, "{MONTH}") || !strings.Contains(s2, e.InvoiceNo) || !strings.Contains(s2, `ref="B5:S8"`) || !strings.Contains(s3, `ref="B5:L9"`) {
		t.Error("bad summary or filter length")
	}
	if !strings.Contains(s3, "=1+1 &lt;A&amp;B&gt;") || strings.Count(s3, "<x:f>") != 3 || !strings.Contains(s3, "J6/G6") || strings.Contains(s3, "J7/G7") {
		t.Error("text interpreted as formula or unknown quantity divided")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Workbook(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Summarize(month, false, nil).Workbook(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestExpenseCalendar(t *testing.T) {
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC).In(time.FixedZone("office", 9*3600))
	d, team, err := ParsePeriod("", "team", now)
	if err != nil || !team || d.Format(time.DateOnly) != "2027-01-01" {
		t.Fatal(d, team, err)
	}
	for _, m := range []string{"2026-13", "1900-04", "2027-02", "2026-01-01"} {
		if _, _, err := ParsePeriod(m, "", now); err == nil {
			t.Fatal(m)
		}
	}
	if _, _, err := ParsePeriod("", "all", now); err == nil {
		t.Fatal("unknown scope accepted")
	}
}
