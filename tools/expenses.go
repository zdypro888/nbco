package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
)

func expenseSchema() map[string]any {
	item := obj(map[string]any{
		"name": p("string", "品名"), "spec": p("string", "规格"),
		"quantity": p("string", "数量，最多三位小数"), "unit": p("string", "单位"),
		"amount": p("string", "该行的总金额，最多两位小数"),
	}, "name", "amount")
	return obj(map[string]any{
		"date": p("string", "发生日 YYYY-MM-DD"), "currency": p("string", "三位币种代码"),
		"total": p("string", "实付总额"), "merchant": p("string", "商家"),
		"invoice_no": p("string", "发票号码"), "invoice_code": p("string", "发票代码"),
		"category": p("string", "费用分类"), "purpose": p("string", "工作用途"),
		"items": map[string]any{"type": "array", "minItems": 1, "maxItems": ledger.MaxItems, "items": item},
	}, "date", "currency", "total", "items")
}

func expenseTools(d Deps, u *store.User) []ai.Tool {
	if u == nil || u.IsWorker {
		return nil
	}
	month := p("string", "月份 YYYY-MM，默认本月")
	scope := enumP("默认仅本人，team 限超级管理员或已授权的财务复核人", "mine", "team")
	ts := []ai.Tool{
		recoverableResultTool(tool("record_expense", "私聊记账。仅在本人明确要求时，用 text 原话或本人凭据 file_id 识别一笔费用、发票或小票，自动分类并核对单价、数量与重复项。若待核对，结合明细和疑点自然追问最需要澄清的一点，保留事实，不猜原因，等本人回答。不要代填、重复登记或使用假设示例。", obj(map[string]any{
			"text":    p("string", "原样转交本人的消费说明，不推测和补写"),
			"file_id": p("integer", "本人上传的凭据，可经 list_recent_files 取得"),
			"entry":   manualEntrySchema(),
		}), func(ctx context.Context, raw json.RawMessage) (string, error) { return recordExpense(ctx, d, u, raw) }),
			func(ctx context.Context, _ json.RawMessage) (string, bool, error) {
				if d.Store == nil || store.IsGroupChannel(interactionChannel(ctx)) {
					return "", false, nil
				}
				key := toolInvocationRequestKey(ctx, u.ID, "record_expense")
				e, err := d.Store.ExpenseRegistration(ctx, u.ID, key, time.Now().Add(-invocationResultTTL))
				if errors.Is(err, store.ErrNotFound) {
					return "", false, nil
				}
				if err != nil {
					return "", false, err
				}
				out, err := expenseResult(ctx, e)
				return out, err == nil, err
			}),
		tool("review_expense", "核对已登记的指定费用版本。仅按操作人明确指示办一件事，reason 来自实际说明。补票请 attach 到本人的原费用，不新建支出。已生成待核对单据可 merge 补到另一笔原单，两个版本都需核准。退款仅登记实际到账，不能支付。先用 expense_report 查最新版本。复核人按明确要求用 return 退回，reason 填需补充的事项。经办人对退回单用 confirm 提交说明，仍需复核人确认才能入账。若出现新问题需再问用户，不得自行确认。", obj(map[string]any{
			"id": p("integer", "费用编号"), "revision": p("integer", "当前版本"),
			"action":        enumP("确认、更正整笔、作废、补附件、并到原单、登记到账退款、退回经办人", "confirm", "correct", "void", "attach", "merge", "refund", "return"),
			"remember_name": p("boolean", "仅在本人明确要求今后统一品名时随 correct 传 true。限单品且同规格单位币种。"),
			"separate":      p("boolean", "仅用户明确说相似记录是另一笔时随 confirm 提交 true"),
			"file_id":       p("integer", "attach 本人凭据文件编号"),
			"target_id":     p("integer", "merge 目标原费用编号"), "target_revision": p("integer", "merge 目标原费用版本"),
			"refund_amount": p("string", "refund 实际退回的正金额，沿用原币种"), "refund_date": p("string", "refund 实际到账日期 YYYY-MM-DD"), "reason": p("string", "本人说明，最多500字"), "replacement": expenseSchema(),
		}, "id", "revision", "action", "reason"), func(ctx context.Context, raw json.RawMessage) (string, error) { return reviewExpense(ctx, d, u, raw) }),
		tool("preview_expense_policy", "财务复核人可用指定月数据逐笔试算核对策略。分类留空为通用范围，已有专项范围不参与通用试算。可传 settings 比较，或在用户要求优化时传 suggest=true 让 AI 只基于汇总给出建议。只读，不代替确认或发布。", obj(map[string]any{
			"category": p("string", "可选分类"), "month": month, "settings": reviewSettingsSchema(), "suggest": p("boolean", "用户要求时才调用模型给建议，与 settings 二选一"),
		}), func(ctx context.Context, raw json.RawMessage) (string, error) {
			return previewExpensePolicy(ctx, d, u, raw)
		}),
		tool("suggest_expense_question", "根据一笔待核对费用的当前版本和实际疑点，建议一个具体追问。只读，不发送、不代答、不确认。", obj(map[string]any{
			"id": p("integer", "费用编号"), "revision": p("integer", "当前版本"), "scope": scope,
		}, "id", "revision"), func(ctx context.Context, raw json.RawMessage) (string, error) {
			return suggestExpenseQuestion(ctx, d, u, raw)
		}),
		tool("propose_expense_policy", "仅限有财务复核权的人员按明确要求起草适用于公司的费用说明或数值策略，提交人工审核。数值策略先用 preview_expense_policy 试算，不可同时设置 require_note。请勿写入任何个人信息、票据编号或个案原文，草稿不产生实际效力。", obj(map[string]any{
			"category": p("string", "匹配费用分类，留空适用于全部类别"), "body": p("string", "准备向全员公开的制度内容，最多 240 字"), "require_note": p("boolean", "发布后是否必须逐笔说明，默认仅提示"), "settings": reviewSettingsSchema(),
		}, "body"), func(ctx context.Context, raw json.RawMessage) (string, error) {
			var in store.ExpensePolicyDraft
			if err := decode(raw, &in); err != nil {
				return invalidToolArgumentsResult(err), nil
			}
			id, err := d.Store.ProposeExpensePolicy(ctx, u.ID, in)
			if errors.Is(err, store.ErrConflict) {
				return rejectedToolResult("policy_conflict", "请核对制度正文、分类和已有草稿，避免重复提交"), nil
			}
			if err != nil {
				return expenseFailure(err)
			}
			return completedToolResult(ctx, fmt.Sprintf("费用制度草稿 #%d 已送审。管理员在全公司费用页审核发布后才生效。", id), map[string]any{"id": id, "status": "draft"}), nil
		}),
		tool("expense_report", "私聊查费用、发票和月报。引用制度时注明编号和范围，只使用已发布内容。制度及个案不授权付款或免除核对。按币种看已入账、待核对及分类，查看购买数量变化和待追问事项。列表条件只过滤明细，id 取当月完整一笔。", obj(map[string]any{
			"statement": p("string", "用户明确要求对账时，传入本月最多 100 条 CSV。表头日期,金额,币种,商家,方向。日期 YYYY-MM-DD，金额为正，方向为支出或退款。仅预览，不记账。"),
			"month":     month, "scope": scope, "status": enumP("筛选状态", "pending", "posted", "void"),
			"id": p("integer", "指定费用编号"), "query": p("string", "品名、票号、经办人等"),
			"limit": boundedIntParam("默认 10，最多 25", 1, 25), "offset": p("integer", "明细起点，从 0 开始"),
		}), func(ctx context.Context, raw json.RawMessage) (string, error) {
			return expenseReport(ctx, d, u, raw, false)
		}),
		tool("export_expenses", "把一个月的费用汇总、流水和品项明细生成 Excel 表格保存到本人文件库。返回文件编号，不会自动外发。", obj(map[string]any{"month": month, "scope": scope}),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				return expenseReport(ctx, d, u, raw, true)
			}),
	}
	for i, t := range ts {
		ts[i].GroupSensitive = true
		ts[i].DirectUserOnly = true
		ts[i].AuditMetadataOnly = true
		ts[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			if d.Store == nil || store.IsGroupChannel(interactionChannel(ctx)) {
				return rejectedToolResult("private_only", "请在个人工作台或私聊中处理费用"), nil
			}
			return t.Handler(ctx, raw)
		}
	}
	return ts
}

func manualEntrySchema() map[string]any {
	s := expenseSchema()
	s["description"] = "仅供用户在费用页手动录入。对话请用 text 或 file_id。"
	return s
}

func expenseFailure(err error) (string, error) {
	for _, known := range []error{store.ErrSeparateExpense, store.ErrExpenseMatch, store.ErrRefundAmount, store.ErrRefundLocked, store.ErrOwnerResponse, store.ErrReviewerRequired, store.ErrProofLimit, store.ErrExpenseAlias, store.ErrExpensePolicyLimit} {
		if errors.Is(err, known) {
			return rejectedToolResult("expense_review", known.Error()), nil
		}
	}
	switch {
	case errors.Is(err, store.ErrDuplicateExpense):
		return rejectedToolResult("duplicate_expense", store.ErrDuplicateExpense.Error()), nil
	case errors.Is(err, store.ErrExpenseLimit):
		return rejectedToolResult("expense_limit", store.ErrExpenseLimit.Error()), nil
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrForbidden):
		return rejectedToolResult("expense_access", "请检查费用或凭据是否存在，且本人有权操作"), nil
	case errors.Is(err, store.ErrConflict):
		return rejectedToolResult("expense_changed", "记录已变动或无法执行此操作，请刷新后核对"), nil
	default:
		return "", errors.New("费用操作未能完成，请先刷新台账，核实记录后再尝试")
	}
}

func expenseResult(ctx context.Context, e ledger.Entry) (string, error) {
	state := map[string]string{ledger.Pending: "待核对，未计入实付", ledger.Posted: "已入账", ledger.Voided: "已作废"}[e.Status]
	label := fmt.Sprintf("费用 #%d（版本 %d）%s，%s %s，%s %s。", e.ID, e.Revision, state, e.Date, e.Title(), e.Currency, e.SignedTotal())
	if e.Status == ledger.Pending {
		for _, m := range e.Matches {
			label += fmt.Sprintf("\n可能对应费用 #%d（版本 %d），%s %s。如为同一笔，可补入原记录。", m.ID, m.Revision, m.Date, m.Title)
		}
		for _, item := range e.Items {
			label += "\n" + item.Name
			if item.Spec != "" {
				label += " " + item.Spec
			}
			if item.Quantity != 0 {
				label += " " + item.Quantity.String() + item.Unit
			}
			label += "，小计 " + item.Amount.String()
		}
		if e.InvoiceNo != "" {
			label += "\n发票号码 " + e.InvoiceNo
		}
		for _, check := range e.Checks {
			label += "\n" + check.Question
		}
	}
	return completedToolResult(ctx, label, map[string]any{"id": e.ID, "revision": e.Revision, "date": e.Date, "status": e.Status, "refund_of": e.RefundOf}), nil
}

func recordExpense(ctx context.Context, d Deps, u *store.User, raw json.RawMessage) (string, error) {
	var a struct {
		Text   string        `json:"text"`
		FileID int64         `json:"file_id"`
		Entry  *ledger.Draft `json:"entry"`
	}
	if err := decode(raw, &a); err != nil {
		return invalidToolArgumentsResult(err), nil
	}
	a.Text = strings.TrimSpace(a.Text)
	if a.FileID < 0 || !ledger.ValidText(a.Text, 2400) || a.Entry == nil && a.Text == "" && a.FileID == 0 {
		return rejectedToolResult("expense_input", "请提供一张凭据或 2400 字以内的一笔消费说明"), nil
	}
	now := ledger.Today(d.TZ)
	in := store.ExpenseInput{FileID: a.FileID, RequestKey: toolInvocationRequestKey(ctx, u.ID, "record_expense")}
	var file *store.File
	var err error
	if a.FileID > 0 {
		file, err = d.Store.ExpenseReceipt(ctx, u.ID, a.FileID)
		if err != nil {
			return expenseFailure(err)
		}
	}
	if a.Entry != nil {
		if a.Text != "" || ctx.Value(resultDataKey{}) != true {
			return rejectedToolResult("expense_input", "对话记账请使用员工原话或本人提交的票据"), nil
		}
		if a.Entry.Total <= 0 {
			return rejectedToolResult("expense_input", "请明确填写实付总额"), nil
		}
		if err := a.Entry.Normalize(now); err != nil {
			return rejectedToolResult("expense_input", err.Error()), nil
		}
		in.Source, in.Draft = "manual", *a.Entry
	} else {
		in.Source = "text"
		if file != nil {
			in.Source = "receipt"
		}
		in.Draft, in.Checks, err = recognizeExpense(ctx, d, u, a.Text, file, now)
		if err != nil {
			return rejectedToolResult("expense_input", err.Error()), nil
		}
	}
	e, err := d.Store.RecordExpense(ctx, u.ID, in, now)
	if err != nil {
		return expenseFailure(err)
	}
	return expenseResult(ctx, e)
}

func reviewExpense(ctx context.Context, d Deps, u *store.User, raw json.RawMessage) (string, error) {
	var r store.ExpenseReview
	if err := decode(raw, &r); err != nil {
		return invalidToolArgumentsResult(err), nil
	}
	now := ledger.Today(d.TZ)
	if r.ID <= 0 || r.Revision <= 0 || strings.TrimSpace(r.Reason) == "" || !ledger.ValidText(r.Reason, 500) || (r.Action == "correct") != (r.Replacement != nil) {
		return rejectedToolResult("expense_input", "请核对编号、版本，附上 500 字内说明。仅更正时提交完整明细"), nil
	}
	if r.Replacement != nil {
		if r.Replacement.Total <= 0 {
			return rejectedToolResult("expense_input", "请填写更正后的总额"), nil
		}
		if err := r.Replacement.Normalize(now); err != nil {
			return rejectedToolResult("expense_input", err.Error()), nil
		}
	}
	e, err := d.Store.ReviewExpense(ctx, u.ID, r, now)
	if err != nil {
		return expenseFailure(err)
	}
	return expenseResult(ctx, e)
}

type expenseQuery struct {
	Statement string `json:"statement"`
	Month     string `json:"month"`
	Scope     string `json:"scope"`
	Status    string `json:"status"`
	ID        int64  `json:"id"`
	Query     string `json:"query"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

func expenseReport(ctx context.Context, d Deps, u *store.User, raw json.RawMessage, export bool) (string, error) {
	var a expenseQuery
	if err := decode(raw, &a); err != nil {
		return invalidToolArgumentsResult(err), nil
	}
	period, team, err := ledger.ParsePeriod(a.Month, a.Scope, ledger.Today(d.TZ))
	if err != nil {
		return rejectedToolResult("expense_input", err.Error()), nil
	}
	if a.ID < 0 || a.Offset < 0 || !ledger.ValidText(a.Query, 128) {
		return rejectedToolResult("expense_input", "请检查编号、明细起点和搜索词"), nil
	}
	r, err := d.Store.ExpenseReport(ctx, u.ID, team, period)
	if err != nil {
		return expenseFailure(err)
	}
	if !export && a.Statement != "" {
		preview, err := r.Reconcile(a.Statement)
		if err != nil {
			return rejectedToolResult("statement", err.Error()), nil
		}
		if len(preview.Rows) > 100 || len(preview.Unmatched) > 100 {
			return rejectedToolResult("statement", "流水或差异较多，请在费用页对账"), nil
		}
		data, _ := json.Marshal(preview)
		return "对账预览，未更改账目。matched 为唯一对应，uncertain 需核对，missing 为没有相符的已入账支出，unmatched 为流水未覆盖的费用编号。" + string(data), nil
	}
	if !export {
		return renderExpenses(r, a), nil
	}
	data, err := r.Workbook(ctx)
	if err != nil {
		return "", errors.New("表格生成失败，请在费用页重新导出")
	}
	refs, err := savePrivateFiles(ctx, d, u, []toolbox.File{{Name: r.Filename(), Data: data}}, store.FileSourceExpenseReport)
	if err != nil || len(refs) != 1 {
		return "", errors.New("无法保存表格，请从费用页直接下载")
	}
	return completedToolResult(ctx, fmt.Sprintf("已在本人文件库保存 %s，文件 #%d。包含完整月度记录，请勿未经本人同意转发。", refs[0].Name, refs[0].ID), map[string]any{"file_id": refs[0].ID, "filename": refs[0].Name}), nil
}

func matchesExpense(e ledger.Entry, query string) bool {
	if query == "" {
		return true
	}
	fields := []string{e.Owner, e.Merchant, e.InvoiceNo, e.InvoiceCode, e.Category, e.Purpose, e.Explanation}
	for _, item := range e.Items {
		fields = append(fields, item.Name, item.Spec, item.Unit)
	}
	for _, v := range fields {
		if strings.Contains(ledger.MatchKey(v), query) {
			return true
		}
	}
	return false
}

func renderExpenses(r ledger.Report, q expenseQuery) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s费用，已入账 %d 笔，待核对 %d 笔，已作废 %d 笔。按到账月扣除已登记退款。\n", r.Months[2], r.ScopeLabel(), r.Posted, r.Pending, r.Voided)
	if q.ID > 0 {
		for _, e := range r.Entries {
			if e.ID == q.ID {
				data, _ := json.Marshal(struct {
					ledger.Entry
					PolicyNotes string `json:"policy_notes,omitempty"`
					Team        bool   `json:"team"`
					CanReview   bool   `json:"can_review"`
				}{e, policyNotes(r, e.Category), r.Team, r.CanReview})
				return string(data)
			}
		}
		return "当前月份及范围内没有该记录。"
	}
	b.WriteString(policyNotes(r, ""))
	for _, a := range r.PriceAlerts[:min(len(r.PriceAlerts), 4)] {
		fmt.Fprintln(&b, "单价上升 · "+a)
	}
	for _, p := range r.Suggestions[:min(len(r.Suggestions), 4)] {
		fmt.Fprintf(&b, "%s 近三个月同类疑点已说明 %d 次，可复核是否需要调整制度。示例费用 #%d，未自动放行。\n", p.Item, p.Count, p.Examples[0].ID)
	}
	for i, t := range r.Totals {
		if i >= 12 {
			b.WriteString("更多币种请查看完整月报。\n")
			break
		}
		fmt.Fprintf(&b, "%s 实付 %s，待核对 %s", t.Currency, t.Posted, t.Pending)
		categories, _ := json.Marshal(t.Categories)
		fmt.Fprintf(&b, "，已入账分类 %s\n", truncate(string(categories), 220))
	}
	for i, t := range r.Trends {
		if i >= 4 {
			b.WriteString("更多数量变化请查看完整月报。\n")
			break
		}
		fmt.Fprintf(&b, "已入账采购量增加：%s\n", t.Question(r.Months))
	}
	query := ledger.MatchKey(q.Query)
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 25)
	matched, shown := 0, 0
	for _, e := range r.Entries {
		if q.Status != "" && q.Status != e.Status || !matchesExpense(e, query) {
			continue
		}
		matched++
		if matched <= q.Offset || shown >= limit || b.Len() > 20000 {
			continue
		}
		shown++
		fmt.Fprintf(&b, "#%d v%d %s %s %s %s %s %s %s", e.ID, e.Revision, e.Status, e.Date, truncate(e.Owner, 36), e.Category, e.Title(), e.Currency, e.SignedTotal())
		if e.Refunded > 0 {
			fmt.Fprintf(&b, " 已退款 %s", e.Refunded)
		}
		if e.Status == ledger.Pending && len(e.Checks) > 0 {
			prompt := e.Checks[0].Question
			for _, check := range e.Checks {
				if check.Kind == "returned" || check.Kind == "resubmitted" {
					prompt = check.Question
					break
				}
			}
			fmt.Fprintf(&b, " 待核对 %d 项：%s", len(e.Checks), prompt)
		}
		if e.Explanation != "" {
			fmt.Fprintf(&b, " 说明：%s", truncate(e.Explanation, 120))
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "明细符合 %d 笔，本页 %d 笔。", matched, shown)
	if q.Offset+shown < matched {
		fmt.Fprintf(&b, "下页 offset=%d。", q.Offset+shown)
	}
	return b.String()
}

func policyNotes(r ledger.Report, category string) string {
	var b strings.Builder
	for _, rule := range r.Policies {
		if rule.Status != "active" || category != "" && !rule.Applies(category) {
			continue
		}
		scope := rule.Category
		if scope == "" {
			scope = "全部分类"
		}
		mode := "参考"
		if rule.RequireNote {
			mode = "需逐笔说明"
		}
		if s := rule.Settings; s != nil {
			if rule.Category == "" {
				if category != "" && ledger.PublishedPlan(r.Policies)[ledger.MatchKey(category)].Settings != nil {
					continue
				}
				scope = "无专项策略的分类"
			}
			mode = fmt.Sprintf("单价涨幅 %d%%，数量涨幅 %d%%，回看 %d 个月，补票相差不超过 %d 天", s.PriceRisePct, s.QuantityRisePct, s.HistoryMonths, s.MatchDays)
		}
		fmt.Fprintf(&b, "\n已发布费用制度 #%d（%s · %s）%s\n", rule.ID, scope, mode, rule.Body)
	}
	return b.String()
}
