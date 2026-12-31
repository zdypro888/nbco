package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/zdypro888/nbco/store"
)

func allowFollowup(w http.ResponseWriter, r *http.Request, u *store.User) bool {
	if u == nil {
		return false
	}
	if u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请使用本人账号查看群聊跟进"})
		return false
	}
	return true
}

func (s *Server) handleTaskFollowups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if !allowFollowup(w, r, u) {
		return
	}
	q := r.URL.Query()
	view := q.Get("view")
	limit, offset := 10, 0
	valid := view == "" || view == "pending" || view == "handled"
	for key, target := range map[string]*int{"limit": &limit, "offset": &offset} {
		if q.Has(key) {
			n, err := strconv.ParseInt(q.Get(key), 10, 32)
			if err != nil || n < 0 {
				valid = false
				break
			}
			*target = int(n)
		}
	}
	var focus int64
	if q.Has("focus") {
		id, err := parseID(q.Get("focus"))
		valid = valid && err == nil
		focus = id
	}
	if !valid || limit > store.MaxFollowupPage {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的跟进筛选或分页参数"})
		return
	}
	page, err := s.store.TelegramFollowupsAt(r.Context(), u.ID, view == "handled", limit, offset, focus)
	if err != nil {
		if canceledRead(r, err) {
			return
		}
		slog.Error("读取群聊跟进失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法读取群聊跟进"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleTaskFollowupReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if !allowFollowup(w, r, u) {
		return
	}
	var err error
	if r.PathValue("id") == "" {
		var batch store.FollowupBatch
		if decodeJSON(w, r, &batch) != nil || !batch.Valid() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请核对选择的跟进记录和操作"})
			return
		}
		err = s.store.ReviewFollowupBatch(r.Context(), u.ID, batch)
	} else {
		var in store.TelegramFollowupReview
		id, parseErr := parseID(r.PathValue("id"))
		if parseErr != nil || decodeJSON(w, r, &in) != nil || !in.Valid() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请指定有效的跟进操作"})
			return
		}
		err = s.store.ReviewTelegramFollowup(r.Context(), u.ID, id, in)
	}
	switch {
	case errors.Is(err, store.ErrFollowupUnavailable):
		writeJSON(w, http.StatusConflict, map[string]string{"error": store.ErrFollowupUnavailable.Error()})
	case err != nil:
		slog.Error("保存群聊跟进失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法确认处理结果，请刷新核对"})
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
