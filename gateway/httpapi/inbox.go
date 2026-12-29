package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zdypro888/nbco/store"
)

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	q := r.URL.Query()
	if q.Get("count") == "1" {
		if q.Has("known") {
			known, err := strconv.ParseUint(q.Get("known"), 10, 31)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的已知未读数。"})
				return
			}
			s.watchUnread(w, r, u.ID, int(known))
			return
		}
		s.writeUnread(w, r, u.ID)
		return
	}
	var before int64
	if q.Has("before") {
		id, err := parseID(q.Get("before"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的站内通知分页参数。"})
			return
		}
		before = id
	}
	page, err := s.store.InboxPage(r.Context(), u.ID, before)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取站内通知失败。"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// A bounded wait holds no database connection. Changes by another instance
// are picked up on the next request. Recheck identity before sending new data.
func (s *Server) watchUnread(w http.ResponseWriter, r *http.Request, userID int64, known int) {
	changed, release := s.store.WatchInbox(userID)
	defer release()
	unread, err := s.store.InboxUnread(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取未读数失败。"})
		return
	}
	if unread == known {
		timer := time.NewTimer(25 * time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-s.stopInboxWatch:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case <-timer.C:
			// The next request starts with a fresh authenticated count.
		case <-changed:
			if current := s.requireUser(w, r); current == nil || current.ID != userID {
				return
			}
			unread, err = s.store.InboxUnread(r.Context(), userID)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取未读数失败。"})
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": unread, "watch": true})
}

func (s *Server) writeUnread(w http.ResponseWriter, r *http.Request, userID int64) {
	unread, err := s.store.InboxUnread(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取未读数失败。"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"unread": unread})
}

// Repeating the exact set is harmless. Never mark messages by an unbounded
// time range, which could include deliveries the user has not seen yet.
func (s *Server) handleReadInbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var args struct {
		IDs []int64 `json:"ids"`
	}
	if err := decodeJSONLimit(w, r, &args, 4096); err != nil || len(args.IDs) == 0 || len(args.IDs) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请指定 1 到 100 条要标记已读的通知。"})
		return
	}
	for _, id := range args.IDs {
		if id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的通知编号。"})
			return
		}
	}
	if err := s.store.MarkInboxRead(r.Context(), u.ID, args.IDs); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能标记已读，请重试。"})
		return
	}
	s.writeUnread(w, r, u.ID)
}

// The inbox grants access only to the file explicitly sent in this message.
// It neither changes library visibility nor turns a file ID in text into a grant.
func (s *Server) handleInboxFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的通知编号。"})
		return
	}
	fileID, err := s.store.InboxFileID(r.Context(), u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "附件不存在或已不可见。"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取附件失败。"})
		return
	}
	s.serveFile(w, r, fileID)
}
