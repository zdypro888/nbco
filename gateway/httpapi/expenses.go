package httpapi

import (
	"errors"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
)

// The web view and the download are projections of the same read-only report.
// Writes go through the normal idempotent tool endpoint, including manual edits.
func (s *Server) handleExpenses(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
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
