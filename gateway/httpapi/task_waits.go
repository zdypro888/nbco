package httpapi

import (
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) handleTaskWaits(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	if u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" {
		writeJSON(w, 403, map[string]string{"error": "请使用管理员本人账号"})
		return
	}
	days, offset := 7, 0
	q := r.URL.Query()
	for key, dst := range map[string]*int{"days": &days, "offset": &offset} {
		if !q.Has(key) {
			continue
		}
		n, err := strconv.Atoi(q.Get(key))
		if err != nil || n < 0 || n > 1000000 || key == "days" && (n < 1 || n > 90) {
			writeJSON(w, 400, map[string]string{"error": "请核对周期和分页"})
			return
		}
		*dst = n
	}
	r0, err := s.store.TaskWaits(r.Context(), u.ID, days, 5, offset)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "暂时无法分析等待时间"})
		return
	}
	writeJSON(w, 200, r0)
}
