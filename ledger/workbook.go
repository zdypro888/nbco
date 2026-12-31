package ledger

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/width"
)

// The empty template owns fonts, panes, print settings, column widths and the
// header labels. Its sixth row is a formatting prototype. Only the three data
// ranges are populated here, without opening or evaluating any user workbook.
//
//go:embed monthly.xlsx
var monthlyTemplate []byte

const (
	headerStyle   = 8
	textStyle     = 11
	countStyle    = 13
	amountStyle   = 15
	dateStyle     = 17
	quantityStyle = 19
	centerStyle   = 20
)

type reportCell struct {
	style          int
	value, formula string
}

func label(s string) reportCell             { return reportCell{style: textStyle, value: s} }
func centered(s string) reportCell          { return reportCell{style: centerStyle, value: s} }
func number(style int, s string) reportCell { return reportCell{style: style, value: s} }
func calc(style int, s, formula string) reportCell {
	return reportCell{style: style, value: s, formula: formula}
}
func quantity(q Quantity) reportCell {
	if q == 0 {
		return reportCell{}
	}
	if q%1000 == 0 {
		return number(countStyle, q.String())
	}
	return number(quantityStyle, q.String())
}

type sheetRows struct {
	ctx context.Context
	*bufio.Writer
	n      int
	cols   []int
	filter bool
}

// Reserve enough room for wrapped CJK and Latin text, up to Excel's maximum.
func textLines(s string, cols int) int {
	lines := 0
	for part := range strings.SplitSeq(s, "\n") {
		n := 0
		for _, r := range part {
			switch width.LookupRune(r).Kind() {
			case width.EastAsianWide, width.EastAsianFullwidth:
				n += 2
			default:
				n++
			}
		}
		lines += max(1, (n+cols-1)/cols)
	}
	return lines
}

func (w *sheetRows) row(cells ...reportCell) {
	if w.ctx.Err() != nil {
		return
	}
	w.n++
	lines := 1
	for i, c := range cells {
		if c.style == textStyle || c.style == centerStyle {
			lines = max(lines, textLines(c.value, w.cols[i]-3))
		}
	}
	fmt.Fprintf(w, `<x:row r="%d" ht="%d" customHeight="1">`, w.n, min(405, 14*lines))
	for i, c := range cells {
		if c.value == "" {
			continue
		}
		fmt.Fprintf(w, `<x:c r="%c%d" s="%d"`, 'B'+i, w.n, c.style)
		if c.style == textStyle || c.style == headerStyle || c.style == centerStyle {
			// Even an invoice beginning with "=" is emitted as literal text.
			w.WriteString(` t="inlineStr"><x:is><x:t xml:space="preserve">`)
			_ = xml.EscapeText(w, []byte(c.value))
			w.WriteString("</x:t></x:is></x:c>")
			continue
		}
		w.WriteByte('>')
		if c.formula != "" {
			w.WriteString("<x:f>")
			_ = xml.EscapeText(w, []byte(c.formula))
			w.WriteString("</x:f>")
		}
		w.WriteString("<x:v>" + c.value + "</x:v></x:c>")
	}
	w.WriteString("</x:row>")
}

func (w *sheetRows) section(headers ...string) {
	w.n++
	cells := make([]reportCell, len(headers))
	for i, s := range headers {
		cells[i] = reportCell{style: headerStyle, value: s}
	}
	w.row(cells...)
}

func (r Report) Workbook(ctx context.Context) ([]byte, error) {
	src, err := zip.NewReader(bytes.NewReader(monthlyTemplate), int64(len(monthlyTemplate)))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, f := range src.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var fill func(*sheetRows)
		switch f.Name {
		case "xl/worksheets/sheet1.xml":
			fill = r.summaryRows
		case "xl/worksheets/sheet2.xml":
			fill = r.chargeRows
		case "xl/worksheets/sheet3.xml":
			fill = r.itemRows
		default:
			if err := archive.Copy(f); err != nil {
				return nil, err
			}
			continue
		}
		data, err := src.Open(f.Name)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(data)
		_ = data.Close()
		if err != nil {
			return nil, err
		}
		top, tail, ok := strings.Cut(string(raw), `<x:row r="6"`)
		_, bottom, end := strings.Cut(tail, "</x:sheetData>")
		if !ok || !end {
			return nil, errors.New("无效的费用模板")
		}
		out, err := archive.Create(f.Name)
		if err != nil {
			return nil, err
		}
		rows := &sheetRows{ctx: ctx, Writer: bufio.NewWriter(out), n: 5}
		var meta struct {
			Columns []struct {
				Width float64 `xml:"width,attr"`
			} `xml:"cols>col"`
		}
		if err := xml.Unmarshal(raw, &meta); err != nil {
			return nil, err
		}
		for _, c := range meta.Columns[1:] {
			rows.cols = append(rows.cols, int(c.Width))
		}
		rows.WriteString(strings.NewReplacer("{MONTH}", r.Months[2], "{SCOPE}", r.ScopeLabel()).Replace(top))
		fill(rows)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows.WriteString("</x:sheetData>")
		if rows.filter && rows.n > 5 {
			fmt.Fprintf(rows, `<x:autoFilter ref="B5:%c%d"/>`, 'A'+len(rows.cols), rows.n)
		}
		rows.WriteString(bottom)
		if err := rows.Flush(); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var statuses = map[string]string{Posted: "已入账", Pending: "待核对", Voided: "已作废"}
var sources = map[string]string{"text": "口述", "receipt": "凭据识别", "manual": "手动填写", "refund": "退款"}

func chargeDate(e Entry) reportCell {
	d, _ := time.Parse(time.DateOnly, e.Date)
	return number(dateStyle, strconv.FormatInt(d.Unix()/86400+25569, 10))
}

func (r Report) chargeRows(w *sheetRows) {
	w.filter = true
	for _, e := range r.Entries {
		var questions []string
		for _, c := range e.Checks {
			questions = append(questions, c.Question)
		}
		w.row(centered(fmt.Sprint(e.ID)), chargeDate(e), centered(e.Owner), centered(statuses[e.Status]), centered(e.Currency),
			number(amountStyle, e.SignedTotal().String()), centered(e.Category), label(e.Title()), label(e.Merchant),
			label(e.InvoiceNo), label(e.InvoiceCode), label(e.Purpose), label(strings.Join(questions, "\n")),
			label(e.Explanation), centered(e.Reviewer), label(e.ProofNames()), number(countStyle, strconv.Itoa(e.Revision)), centered(sources[e.Source]))
	}
}

func (r Report) itemRows(w *sheetRows) {
	w.filter = true
	for _, e := range r.Entries {
		for _, item := range e.Items {
			var price reportCell
			amount := item.Amount
			if e.RefundOf > 0 {
				amount = -amount
			}
			if item.Quantity > 0 {
				row := w.n + 1
				price = calc(amountStyle, strconv.FormatFloat(float64(item.Amount)*10/float64(item.Quantity), 'f', 8, 64), fmt.Sprintf(`IF(G%d>0,J%d/G%d,"")`, row, row, row))
			}
			w.row(centered(fmt.Sprint(e.ID)), chargeDate(e), centered(statuses[e.Status]), label(item.Name), label(item.Spec),
				quantity(item.Quantity), centered(item.Unit), centered(e.Currency), number(amountStyle, amount.String()), price, centered(e.Owner))
		}
	}
}

// Use bounded ranges over charges, never the repeated line items. Store the
// matching exact values as caches for readers that do not calculate formulas.
type summary struct {
	paid, pending         Money
	posted, waiting, void int
}

func (s *summary) add(e Entry) {
	switch e.Status {
	case Posted:
		s.paid += e.SignedTotal()
		s.posted++
	case Pending:
		s.pending += e.Total
		s.waiting++
	case Voided:
		s.void++
	}
}

func (r Report) summaryRows(w *sheetRows) {
	byCurrency := map[string]*summary{}
	byCategory := map[string]map[string]*summary{}
	for _, e := range r.Entries {
		if byCurrency[e.Currency] == nil {
			byCurrency[e.Currency] = &summary{}
			byCategory[e.Currency] = map[string]*summary{}
		}
		byCurrency[e.Currency].add(e)
		if e.Status == Voided {
			continue
		}
		m := byCategory[e.Currency]
		if m[e.Category] == nil {
			m[e.Category] = &summary{}
		}
		m[e.Category].add(e)
	}
	if len(byCurrency) == 0 {
		w.row(label("本月暂无费用"))
		return
	}
	ref := func(col string) string { return fmt.Sprintf("'费用流水'!$%s$6:$%s$%d", col, col, 5+len(r.Entries)) }
	criteria := func(status string, category bool) string {
		col := "B"
		if category {
			col = "C"
		}
		args := fmt.Sprintf(`%s,%s%d,%s,"%s"`, ref("F"), col, w.n+1, ref("E"), statuses[status])
		if category {
			// SUMIFS/COUNTIFS interpret '*', '?' and '~' as wildcards.
			args += fmt.Sprintf(`,%s,"="&SUBSTITUTE(SUBSTITUTE(SUBSTITUTE(B%d,"~","~~"),"*","~*"),"?","~?")`, ref("H"), w.n+1)
		}
		return args
	}
	count := func(n int, filter string) reportCell {
		return calc(countStyle, strconv.Itoa(n), "COUNTIFS("+filter+")")
	}
	sum := func(v Money, filter string) reportCell {
		return calc(amountStyle, v.String(), "SUMIFS("+ref("G")+","+filter+")")
	}
	currencies := slices.Sorted(maps.Keys(byCurrency))
	for _, currency := range currencies {
		t := byCurrency[currency]
		p, q := criteria(Posted, false), criteria(Pending, false)
		w.row(label(currency), count(t.posted, p), sum(t.paid, p), count(t.waiting, q), sum(t.pending, q), count(t.void, criteria(Voided, false)))
	}
	if r.Posted+r.Pending > 0 {
		w.section("费用分类", "币种", "已入账笔数", "实付金额", "待核对笔数", "待核对金额")
		for _, currency := range currencies {
			groups := byCategory[currency]
			for _, category := range slices.Sorted(maps.Keys(groups)) {
				t := groups[category]
				p, q := criteria(Posted, true), criteria(Pending, true)
				w.row(label(category), label(currency), count(t.posted, p), sum(t.paid, p), count(t.waiting, q), sum(t.pending, q))
			}
		}
	}
	if len(r.PriceAlerts) > 0 {
		w.section("单价变化（按可比品项加权）")
		for _, text := range r.PriceAlerts {
			w.row(label(text))
		}
	}
	if len(r.Trends) > 0 {
		w.section("购买量增加的品项", "规格", "单位（币种）", r.Months[0], r.Months[1], r.Months[2])
		for _, t := range r.Trends {
			q := t.Quantities
			name := t.Name
			if t.Category != "" {
				name = t.Category + " · " + name
			}
			w.row(label(name), label(t.Spec), label(t.Unit+" ("+t.Currency+")"), quantity(q[0]), quantity(q[1]), quantity(q[2]))
			w.row(label(t.Reference()))
		}
	}
}
