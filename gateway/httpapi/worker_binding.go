package httpapi

import (
	"errors"
	"net/http"

	"github.com/zdypro888/nbco/store"
)

// Fetch only an already approved binding. Keep this endpoint out of the
// assistant's API catalog and the delegated ihtml data bridge.
func (s *Server) handleWorkerBindingCode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("X-Ihtml-User") != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请在控制中心的 AI 员工页面查看绑定码。"})
		return
	}
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil || u.IsWorker {
		http.NotFound(w, r)
		return
	}
	code, expires, err := s.store.WebWorkerBindCode(r.Context(), u.ID, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有可查看的绑定码。请刷新状态，核对是否已绑定或过期。"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法读取绑定码，请稍后重试。"})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"code": code, "expires_at": expires, "worker_id": id})
	}
}
