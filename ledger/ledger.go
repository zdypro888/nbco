// Package ledger defines an internal expense register. Amounts are exact
// hundredths and quantities are thousandths, including at JSON boundaries.
package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/currency"
	"golang.org/x/text/unicode/norm"
)

const (
	Pending  = "pending"
	Posted   = "posted"
	Voided   = "void"
	MaxItems = 24
	// Leave headroom for quantity and amount sums in a monthly export.
	MaxEntries = 10000
)

type Money int64
type Quantity int64

func decimal(raw []byte, places int) (int64, error) {
	raw = bytes.TrimSpace(raw)
	s := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, err
		}
	}
	if s == "" || bytes.Equal(raw, []byte("null")) {
		return 0, nil
	}
	whole, frac, point := strings.Cut(s, ".")
	if whole == "" || len(whole) > 12 || len(frac) > places || point && frac == "" {
		return 0, errors.New("数值或小数位数不正确")
	}
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			return 0, errors.New("请填写非负十进制数")
		}
	}
	return strconv.ParseInt(whole+frac+strings.Repeat("0", places-len(frac)), 10, 64)
}
func (v *Money) UnmarshalJSON(raw []byte) error {
	n, err := decimal(raw, 2)
	if err != nil {
		return errors.New("金额最多保留两位小数")
	}
	*v = Money(n)
	return nil
}
func (v *Quantity) UnmarshalJSON(raw []byte) error {
	n, err := decimal(raw, 3)
	if err != nil {
		return errors.New("数量最多保留三位小数")
	}
	*v = Quantity(n)
	return nil
}
func (m Money) String() string {
	if m < 0 {
		return fmt.Sprintf("-%d.%02d", -(m / 100), -(m % 100))
	}
	return fmt.Sprintf("%d.%02d", m/100, m%100)
}
func (q Quantity) String() string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%03d", q/1000, q%1000), "0"), ".")
}
func (m Money) MarshalJSON() ([]byte, error)    { return json.Marshal(m.String()) }
func (q Quantity) MarshalJSON() ([]byte, error) { return json.Marshal(q.String()) }

type Item struct {
	Name     string   `json:"name"`
	Spec     string   `json:"spec,omitempty"`
	Quantity Quantity `json:"quantity,omitempty"`
	Unit     string   `json:"unit,omitempty"`
	Amount   Money    `json:"amount"`
}

type Draft struct {
	Date        string `json:"date"`
	Currency    string `json:"currency"`
	Total       Money  `json:"total"`
	Merchant    string `json:"merchant,omitempty"`
	InvoiceNo   string `json:"invoice_no,omitempty"`
	InvoiceCode string `json:"invoice_code,omitempty"`
	Category    string `json:"category"`
	Purpose     string `json:"purpose,omitempty"`
	Items       []Item `json:"items"`
}

type Check struct {
	Kind     string `json:"kind"`
	Question string `json:"question"`
}

type Proof struct {
	FileID   int64  `json:"file_id"`
	Filename string `json:"filename"`
}

type Match struct {
	ID       int64  `json:"id"`
	Revision int    `json:"revision"`
	Date     string `json:"date"`
	Title    string `json:"title"`
}

type Entry struct {
	PriorExplanation string  `json:"prior_explanation,omitempty"`
	RefundOf         int64   `json:"refund_of,omitempty"`
	Refunded         Money   `json:"refunded,omitempty"`
	Proofs           []Proof `json:"proofs,omitempty"`
	Matches          []Match `json:"matches,omitempty"`
	ID               int64   `json:"id"`
	OwnerID          int64   `json:"owner_id"`
	Owner            string  `json:"owner"`
	FileID           int64   `json:"file_id,omitempty"`
	Filename         string  `json:"filename,omitempty"`
	Source           string  `json:"source"`
	Draft
	Status      string    `json:"status"`
	Revision    int       `json:"revision"`
	Checks      []Check   `json:"checks,omitempty"`
	Explanation string    `json:"explanation,omitempty"`
	Reviewer    string    `json:"reviewer,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SignedTotal gives the cash impact, distinct from the validated positive
// face value on a refund. No implied change to purchased quantities.
func (e Entry) SignedTotal() Money {
	if e.RefundOf > 0 {
		return -e.Total
	}
	return e.Total
}

func (e Entry) ProofNames() string {
	names := make([]string, 0, len(e.Proofs)+1)
	if e.Filename != "" {
		names = append(names, e.Filename)
	}
	for _, f := range e.Proofs {
		names = append(names, f.Filename)
	}
	return strings.Join(names, "\n")
}

func ValidText(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !strings.ContainsRune(s, 0)
}

func (d *Draft) Normalize(today time.Time) error {
	d.Currency = strings.ToUpper(strings.TrimSpace(d.Currency))
	unit, err := currency.ParseISO(d.Currency)
	if err != nil || unit == currency.XXX {
		return errors.New("请确认币种，例如 CNY、JPY 或 USD")
	}
	scale, _ := currency.Standard.Rounding(unit)
	if scale > 2 {
		return errors.New("暂不支持最小单位超过两位小数的币种")
	}
	d.Date = strings.TrimSpace(d.Date)
	if _, err := time.Parse(time.DateOnly, d.Date); err != nil || d.Date > today.Format(time.DateOnly) || d.Date < "1901-01-01" {
		return errors.New("请填写实际发生日期，不能晚于今天")
	}
	d.Merchant = strings.TrimSpace(d.Merchant)
	d.InvoiceCode = strings.TrimSpace(d.InvoiceCode)
	d.InvoiceNo = strings.TrimSpace(d.InvoiceNo)
	d.Category = strings.TrimSpace(d.Category)
	d.Purpose = strings.TrimSpace(d.Purpose)
	if d.Category == "" {
		d.Category = "未分类"
	}
	if !ValidText(d.Merchant, 128) || !ValidText(d.InvoiceNo, 64) || !ValidText(d.InvoiceCode, 32) || !ValidText(d.Category, 32) || !ValidText(d.Purpose, 500) {
		return errors.New("商家、发票信息、分类或用途过长")
	}
	if d.InvoiceCode != "" && d.InvoiceNo == "" {
		return errors.New("请一并填写发票号码")
	}
	if len(d.Items) < 1 || len(d.Items) > MaxItems {
		return fmt.Errorf("每笔需包含 1 至 %d 项明细", MaxItems)
	}
	var sum Money
	for i := range d.Items {
		item := &d.Items[i]
		item.Name = strings.TrimSpace(item.Name)
		item.Spec = strings.TrimSpace(item.Spec)
		item.Unit = strings.TrimSpace(item.Unit)
		if item.Name == "" || !ValidText(item.Name, 100) || !ValidText(item.Spec, 80) || !ValidText(item.Unit, 16) {
			return errors.New("请核对品名、规格和单位")
		}
		if item.Quantity < 0 || item.Quantity > 1_000_000_000 || (item.Quantity == 0) != (item.Unit == "") {
			return errors.New("数量和单位请一起填写，或一起留空")
		}
		if item.Amount == 0 && len(d.Items) == 1 {
			item.Amount = d.Total
		}
		if item.Amount <= 0 || item.Amount > 99_999_999_999 || scale == 0 && item.Amount%100 != 0 {
			return errors.New("请核对明细实付金额和币种，金额必须为正")
		}
		sum += item.Amount
	}
	if d.Total == 0 {
		d.Total = sum
	}
	if d.Total != sum {
		return fmt.Errorf("明细合计 %s 与实付 %s 不一致，请核对税费或折扣", sum, d.Total)
	}
	if sum > 99_999_999_999 {
		return errors.New("单笔金额超出支持范围")
	}
	return nil
}

// MatchKey does not guess conversions between packs, bottles or sizes.
func MatchKey(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(s))
}

func (d Draft) InvoiceKey() string {
	number := MatchKey(d.InvoiceNo)
	if number == "" {
		return ""
	}
	// Short serials are not globally unique without the issuer or invoice code.
	code := MatchKey(d.InvoiceCode)
	if utf8.RuneCountInString(number) >= 16 {
		code = ""
	} else if code == "" {
		code = MatchKey(d.Merchant)
		if code == "" {
			return ""
		}
	}
	return code + "\x1f" + number
}

func (d Draft) Title() string {
	if len(d.Items) == 0 {
		return d.Category
	}
	s := d.Items[0].Name
	if len(d.Items) > 1 {
		s += fmt.Sprintf("等 %d 项", len(d.Items))
	}
	return s
}
