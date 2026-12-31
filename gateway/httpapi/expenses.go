package httpapi

import (
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
)

// The web view and the download are projections of the same read-only report.
// Writes go through the normal idempotent tool endpoint, including manual edits.
func (s *Server) handleExpenses(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	q := r.URL.Query()
	today := ledger.Today(s.deps.TZ)
	month, team, err := ledger.ParsePeriod(q.Get("month"), q.Get("scope"), today)
	format := q.Get("format")
	if err != nil || format != "" && format != "xlsx" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请核对费用月份、范围和导出格式"})
		return
	}
	report, err := s.store.ExpenseReport(r.Context(), u.ID, team, month)
	switch {
	case errors.Is(err, store.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "没有权限查看此范围的费用"})
		return
	case errors.Is(err, store.ErrExpenseLimit):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": store.ErrExpenseLimit.Error()})
		return
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "费用记录读取失败"})
		return
	}
	if format == "xlsx" {
		data, err := report.Workbook(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "费用表格生成失败"})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": report.Filename()}))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ledger.Report
		Today string `json:"today"`
	}{report, today.Format(time.DateOnly)})
}

func (s *Server) handleExpenseProof(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	id, e1 := parseID(r.PathValue("id"))
	file, e2 := parseID(r.PathValue("file"))
	if e1 != nil || e2 != nil || !s.store.CanReadProof(r.Context(), u.ID, id, file) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "凭据不存在或无权查看"})
		return
	}
	s.serveFile(w, r, file)
}

func (s *Server) handleExpenseHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "费用编号无效"})
		return
	}
	items, err := s.store.ExpenseHistory(r.Context(), u.ID, id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "记录不存在或无权查看"})
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	var req struct {
		Statement string `json:"statement"`
		Month     string `json:"month"`
		Scope     string `json:"scope"`
	}
	if decodeJSONLimit(w, r, &req, 3<<20) != nil {
		writeJSON(w, 400, map[string]string{"error": "请提供 1 MB 以内的当月流水"})
		return
	}
	p, team, err := ledger.ParsePeriod(req.Month, req.Scope, ledger.Today(s.deps.TZ))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	report, err := s.store.ExpenseReport(r.Context(), u.ID, team, p)
	if err != nil {
		if errors.Is(err, store.ErrForbidden) {
			writeJSON(w, 403, map[string]string{"error": "没有权限核对该范围"})
			return
		}
		writeJSON(w, 500, map[string]string{"error": "月报读取失败"})
		return
	}
	preview, err := report.Reconcile(req.Statement)
	if err != nil {
		writeJSON(w, 422, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, preview)
}

func (s *Server) requireExpenseUser(w http.ResponseWriter, r *http.Request) *store.User {
	u := s.requireUser(w, r)
	if u != nil && (u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请使用本人账号处理费用"})
		return nil
	}
	return u
}

func (s *Server) handleExpensePolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	if !u.IsSuperadmin {
		writeJSON(w, 403, map[string]string{"error": "仅管理员可审核费用制度"})
		return
	}
	id, err := parseID(r.PathValue("id"))
	var in struct {
		Action    string `json:"action"`
		ReplaceID *int64 `json:"replace_id"`
	}
	if err != nil || decodeJSON(w, r, &in) != nil || in.Action != "publish" && in.Action != "reject" && in.Action != "retire" {
		writeJSON(w, 400, map[string]string{"error": "请核对制度和审核操作"})
		return
	}
	err = s.store.DecideExpensePolicyReplacing(r.Context(), u.ID, id, in.Action, in.ReplaceID)
	switch {
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, 409, map[string]string{"error": "制度状态已变更，请刷新后核对"})
	case errors.Is(err, store.ErrExpensePolicyLimit):
		writeJSON(w, 409, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "费用制度处理未完成，请刷新后核对"})
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) handleForgetExpenseAlias(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireExpenseUser(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil || s.store.ForgetExpenseAlias(r.Context(), u.ID, id) != nil {
		writeJSON(w, 404, map[string]string{"error": "未找到该品名记录，请刷新"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
