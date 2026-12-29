package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/zdypro888/nbco/store"
)

func (s *Server) handleTaskActivity(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	q := r.URL.Query()
	id, err := parseID(r.PathValue("id"))
	var before, fileBefore int64
	if err == nil && q.Has("before") {
		before, err = parseID(q.Get("before"))
	}
	if err == nil && q.Has("file_before") {
		fileBefore, err = parseID(q.Get("file_before"))
	}
	if err != nil || (before > 0 && fileBefore > 0) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的任务编号或分页参数。"})
		return
	}
	activity, err := s.store.TaskActivityForUser(r.Context(), id, u.ID, before, fileBefore)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务不存在或已不可见。"})
	case err != nil:
		slog.Error("读取任务动态失败", "user", u.ID, "task", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务动态失败。"})
	default:
		writeJSON(w, http.StatusOK, activity)
	}
}
