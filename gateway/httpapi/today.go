package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/zdypro888/nbco/store"
)

func (s *Server) handleToday(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	if u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" {
		writeJSON(w, 403, map[string]string{"error": "请使用本人账号查看待办"})
		return
	}
	q := r.URL.Query()
	if q.Has("item") {
		id, err := parseID(q.Get("item"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "请核对待办编号"})
			return
		}
		entry, err := s.store.GetDayEntry(r.Context(), u.ID, id, "", "")
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, 404, map[string]string{"error": "待办不存在或不可见"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "待办查询失败"})
			return
		}
		writeJSON(w, 200, entry)
		return
	}
	if q.Has("material") {
		id, err := parseID(q.Get("material"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "请核对材料编号"})
			return
		}
		m, err := s.store.DayMaterial(r.Context(), u.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, 404, map[string]string{"error": "材料已处理或不可见"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "材料查询失败"})
			return
		}
		writeJSON(w, 200, map[string]any{"material": m, "revision": m.UpdatedAt.UnixMicro()})
		return
	}
	offset, err := strconv.Atoi(q.Get("offset"))
	if (err != nil && q.Get("offset") != "") || offset < 0 || offset > 1000000 {
		writeJSON(w, 400, map[string]string{"error": "请检查分页起点"})
		return
	}
	page, err := s.store.TodayForSource(r.Context(), u.ID, 6, offset, q.Get("later") == "1", q.Get("source"))
	if errors.Is(err, store.ErrConflict) {
		writeJSON(w, 400, map[string]string{"error": "请检查来源或分页起点"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "今日待办读取失败"})
		return
	}
	writeJSON(w, 200, page)
}
