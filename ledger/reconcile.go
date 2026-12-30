package ledger

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// Reconcile is a read-only preview of the selected report. A pair must
// be unique in both directions. Do not consume candidates greedily.
type StatementRow struct {
	Row        int     `json:"row"`
	Date       string  `json:"date"`
	Currency   string  `json:"currency"`
	Amount     Money   `json:"amount"`
	Refund     bool    `json:"refund,omitempty"`
	Merchant   string  `json:"merchant,omitempty"`
	Candidates []int64 `json:"candidates,omitempty"`
	Status     string  `json:"status"`
}
type Reconciliation struct {
	Rows      []StatementRow `json:"rows"`
	Unmatched []int64        `json:"unmatched"`
	Matched   int            `json:"matched"`
	Uncertain int            `json:"uncertain"`
}

func (r Report) Reconcile(raw string) (Reconciliation, error) {
	var out Reconciliation
	if !utf8.ValidString(raw) || len(raw) > 1024*1024 || strings.ContainsRune(raw, 0) {
		return out, errors.New("请使用 1 MB 以内的 UTF-8 CSV 或制表符文本")
	}
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	reader := csv.NewReader(strings.NewReader(raw))
	if first, _, _ := strings.Cut(raw, "\n"); strings.Contains(first, "\t") {
		reader.Comma = '\t'
	}
	head, err := reader.Read()
	if err != nil {
		return out, errors.New("请提供表头和流水")
	}
	columns := map[string]int{}
	for i, s := range head {
		var name string
		switch MatchKey(s) {
		case "交易日期", "日期", "交易日", "date":
			name = "date"
		case "商户", "商家", "对方", "merchant", "交易对方":
			name = "merchant"
		case "金额", "交易金额", "实付金额", "amount":
			name = "amount"
		case "币种", "货币", "currency":
			name = "currency"
		case "方向", "类型", "direction", "收支":
			name = "direction"
		default:
			continue
		}
		if _, ok := columns[name]; ok {
			return out, errors.New("表头有重复字段，请只保留一列")
		}
		columns[name] = i
	}
	for _, name := range []string{"date", "amount", "currency"} {
		if _, ok := columns[name]; !ok {
			return out, errors.New("表头需包含日期、金额、币种，可另加商家和方向")
		}
	}
	type key struct {
		date, currency string
		value          Money
		refund         bool
	}
	byKey := map[key][]*Entry{}
	for i := range r.Entries {
		e := &r.Entries[i]
		if e.Status != Posted {
			continue
		}
		k := key{e.Date, e.Currency, e.Total, e.RefundOf > 0}
		byKey[k] = append(byKey[k], e)
	}
	claims := map[int64]int{}
	for line := 2; ; line++ {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, fmt.Errorf("第 %d 行列数或引号不正确", line)
		}
		if line > 2001 {
			return out, errors.New("一次最多核对 2000 条流水")
		}
		text := func(k string) string {
			if i, ok := columns[k]; ok {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		s := StatementRow{Row: line, Date: strings.ReplaceAll(text("date"), "/", "-"), Currency: strings.ToUpper(text("currency")), Merchant: text("merchant")}
		if _, err := time.Parse(time.DateOnly, s.Date); err != nil || !strings.HasPrefix(s.Date, r.Months[2]+"-") {
			return out, fmt.Errorf("第 %d 行请使用所选月份的 YYYY-MM-DD 日期", line)
		}
		switch MatchKey(text("direction")) {
		case "", "支出", "付款", "debit", "expense":
		case "退款", "refund":
			s.Refund = true
		default:
			return out, fmt.Errorf("第 %d 行方向请选择支出或退款", line)
		}
		if err := s.Amount.UnmarshalJSON([]byte(text("amount"))); err != nil || s.Amount <= 0 || !ValidText(s.Merchant, 128) {
			return out, fmt.Errorf("第 %d 行请使用正金额，退款在方向列注明，商家最多 128 字", line)
		}
		proof := Draft{Date: s.Date, Currency: s.Currency, Total: s.Amount, Items: []Item{{Name: "对账", Amount: s.Amount}}}
		if proof.Normalize(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)) != nil {
			return out, fmt.Errorf("第 %d 行金额或币种不正确", line)
		}
		for _, candidate := range byKey[key{s.Date, s.Currency, s.Amount, s.Refund}] {
			if s.Merchant != "" && MatchKey(candidate.Merchant) != MatchKey(s.Merchant) {
				continue
			}
			claims[candidate.ID]++
			if len(s.Candidates) < 10 {
				s.Candidates = append(s.Candidates, candidate.ID)
			}
		}
		out.Rows = append(out.Rows, s)
	}
	if len(out.Rows) == 0 {
		return out, errors.New("表头后至少需要一条流水")
	}
	for i := range out.Rows {
		row := &out.Rows[i]
		switch {
		case len(row.Candidates) == 0:
			row.Status = "missing"
		case len(row.Candidates) == 1 && claims[row.Candidates[0]] == 1:
			row.Status = "matched"
			out.Matched++
		default:
			row.Status = "uncertain"
			out.Uncertain++
		}
	}
	for _, e := range r.Entries {
		if e.Status == Posted && claims[e.ID] == 0 {
			out.Unmatched = append(out.Unmatched, e.ID)
		}
	}
	return out, nil
}
